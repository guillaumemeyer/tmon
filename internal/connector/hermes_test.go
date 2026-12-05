package connector

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/guillaumemeyer/tmon/internal/agent"
	"github.com/guillaumemeyer/tmon/internal/config"

	_ "modernc.org/sqlite"
)

// hermesFixtureHome points hermesHome at a temp ~/.hermes layout and returns
// the home path. Optional profile homes are created under profiles/.
func hermesFixtureHome(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, ".hermes")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	// Minimal install marker.
	writeFile(t, filepath.Join(home, "config.yaml"), "model:\n  default: deepseek-v4-flash\n")
	old := hermesHome
	hermesHome = func() string { return home }
	t.Cleanup(func() { hermesHome = old })
	return home
}

func hermesTestCfg(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Defaults()
	cfg.StateDir = t.TempDir()
	cfg.HookStateDir = filepath.Join(cfg.StateDir, "hooks")
	cfg.ConnectorFreshness = time.Minute
	return cfg
}

// stubHermesProcs replaces process discovery with a fixed list.
func stubHermesProcs(t *testing.T, procs []hermesProc) {
	t.Helper()
	oldList := hermesListPIDs
	oldCmd := hermesReadCmdline
	oldCWD := hermesReadCWD
	oldEnv := hermesReadEnv
	oldStart := hermesReadStart
	byPID := make(map[int]hermesProc, len(procs))
	pids := make([]int, 0, len(procs))
	for _, p := range procs {
		byPID[p.pid] = p
		pids = append(pids, p.pid)
	}
	hermesListPIDs = func() ([]int, error) { return pids, nil }
	hermesReadCmdline = func(pid int) (string, error) {
		if p, ok := byPID[pid]; ok {
			return p.cmdline, nil
		}
		return "", os.ErrNotExist
	}
	hermesReadCWD = func(pid int) (string, error) {
		if p, ok := byPID[pid]; ok && p.cwdFull != "" {
			return p.cwdFull, nil
		}
		return "", os.ErrNotExist
	}
	hermesReadEnv = func(pid int, key string) string {
		if p, ok := byPID[pid]; ok && key == "HERMES_HOME" {
			return p.envHome
		}
		return ""
	}
	hermesReadStart = func(pid int) (int64, error) {
		if p, ok := byPID[pid]; ok {
			return p.startedAt, nil
		}
		return 0, os.ErrNotExist
	}
	t.Cleanup(func() {
		hermesListPIDs = oldList
		hermesReadCmdline = oldCmd
		hermesReadCWD = oldCWD
		hermesReadEnv = oldEnv
		hermesReadStart = oldStart
	})
}

// writeHermesStateDB creates a minimal state.db with one open local session.
func writeHermesStateDB(t *testing.T, home string, s hermesSession, lastMsgAt int64) {
	t.Helper()
	path := filepath.Join(home, "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE sessions (
			id TEXT PRIMARY KEY,
			source TEXT NOT NULL,
			created_source TEXT,
			title TEXT,
			model TEXT,
			cwd TEXT,
			input_tokens INTEGER DEFAULT 0,
			output_tokens INTEGER DEFAULT 0,
			cache_read_tokens INTEGER DEFAULT 0,
			api_call_count INTEGER DEFAULT 0,
			started_at REAL NOT NULL,
			ended_at REAL,
			archived INTEGER DEFAULT 0
		);
		CREATE TABLE messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT NOT NULL,
			role TEXT NOT NULL,
			content TEXT,
			timestamp REAL NOT NULL,
			active INTEGER DEFAULT 1
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(
		`INSERT INTO sessions (id, source, created_source, title, model, cwd, input_tokens, output_tokens, cache_read_tokens, api_call_count, started_at, ended_at, archived)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, 0)`,
		s.ID, s.Source, s.CreatedSource, s.Title, s.Model, s.CWD, s.InTokens, s.OutTokens, s.CacheRead, s.APICalls, s.StartedAt,
	)
	if err != nil {
		t.Fatal(err)
	}
	if lastMsgAt > 0 {
		_, err = db.Exec(
			`INSERT INTO messages (session_id, role, content, timestamp) VALUES (?, 'assistant', 'hi', ?)`,
			s.ID, float64(lastMsgAt),
		)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestHermesContextTokens(t *testing.T) {
	// Single-call session: in + cache_read ≈ CLI last_prompt (the 0%→1% case).
	if got := hermesContextTokens(&hermesSession{InTokens: 4440, CacheRead: 896, OutTokens: 64, APICalls: 1}); got != 5336 {
		t.Errorf("single call = %d, want 5336", got)
	}
	// Multi-call: average prompt-side tokens so cumulative cache does not
	// report multi-window totals.
	if got := hermesContextTokens(&hermesSession{InTokens: 22498, CacheRead: 740992, APICalls: 31}); got != (22498+740992)/31 {
		t.Errorf("multi call avg = %d, want %d", got, (22498+740992)/31)
	}
	// No prompt-side data: fall back to output-only lifetime when present.
	if got := hermesContextTokens(&hermesSession{OutTokens: 15}); got != 15 {
		t.Errorf("fallback = %d, want 15", got)
	}
	if got := hermesContextTokens(nil); got != 0 {
		t.Errorf("nil = %d, want 0", got)
	}
}

func TestLookupModelWindowDeterministic(t *testing.T) {
	// The model appears under two providers with different windows. Map
	// iteration order is randomized, so the old first-match walk returned
	// either value depending on the run; the walk must now always return the
	// smallest one.
	body := `{
		"deepseek": {"models": {"deepseek-v4-flash": {"limit": {"context": 1048576}}}},
		"deepseek-moe": {"models": {"deepseek-v4-flash": {"limit": {"context": 1000000}}}}
	}`
	path := filepath.Join(t.TempDir(), "models_dev_cache.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if got := lookupModelWindow(path, "deepseek-v4-flash"); got != 1000000 {
			t.Fatalf("run %d: lookupModelWindow = %d, want 1000000 (min of both matches)", i, got)
		}
	}
}

func TestLookupModelWindowSingleMatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models_dev_cache.json")
	if err := os.WriteFile(path, []byte(`{"deepseek":{"models":{"deepseek-v4-flash":{"limit":{"context":1000000}}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lookupModelWindow(path, "deepseek-v4-flash"); got != 1000000 {
		t.Errorf("lookupModelWindow = %d, want 1000000", got)
	}
}

func TestLookupModelWindowNoMatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models_dev_cache.json")
	if err := os.WriteFile(path, []byte(`{"deepseek":{"models":{"deepseek-v4-flash":{"limit":{"context":1000000}}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lookupModelWindow(path, "no-such-model"); got != 0 {
		t.Errorf("lookupModelWindow = %d, want 0", got)
	}
	if got := lookupModelWindow(filepath.Join(t.TempDir(), "missing.json"), "deepseek-v4-flash"); got != 0 {
		t.Errorf("missing file = %d, want 0", got)
	}
	if got := lookupModelWindow(path, ""); got != 0 {
		t.Errorf("empty model = %d, want 0", got)
	}
}

func TestLookupModelWindowExactWinsOverSubstring(t *testing.T) {
	// A different model whose id merely contains the target (deepseek-v4-
	// flash-free) must not cap the real model's window: an exact final
	// segment beats any substring match.
	body := `{
		"opencode": {"models": {"deepseek-v4-flash-free": {"limit": {"context": 200000}}}},
		"deepseek": {"models": {"deepseek-v4-flash": {"limit": {"context": 1000000}}}}
	}`
	path := filepath.Join(t.TempDir(), "models_dev_cache.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if got := lookupModelWindow(path, "deepseek-v4-flash"); got != 1000000 {
			t.Fatalf("run %d: lookupModelWindow = %d, want 1000000 (exact wins over substring)", i, got)
		}
	}
}

func TestLookupModelWindowSubstringOnlyFallback(t *testing.T) {
	// With no exact segment present, a substring match still resolves, so a
	// slightly different listing (e.g. provider/model suffixes) keeps a
	// conservative window instead of falling back to "context: ?".
	path := filepath.Join(t.TempDir(), "models_dev_cache.json")
	if err := os.WriteFile(path, []byte(`{"opencode":{"models":{"deepseek-v4-flash-free":{"limit":{"context":200000}}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lookupModelWindow(path, "deepseek-v4-flash"); got != 200000 {
		t.Errorf("lookupModelWindow = %d, want 200000 (substring fallback)", got)
	}
}

func TestHermesProbeUsageIncludesCacheRead(t *testing.T) {
	home := hermesFixtureHome(t)
	// Mirror the live "Exploring the tmon codebase" row: one API call with
	// cache so the popup can show 1% of a 1M window after rounding.
	writeHermesStateDB(t, home, hermesSession{
		ID: "sess1", Source: "tui", Title: "Exploring the tmon codebase",
		Model: "deepseek-v4-flash", CWD: "/home/guillaume/code/tmon",
		InTokens: 4440, OutTokens: 64, CacheRead: 896, APICalls: 1,
		StartedAt: float64(time.Now().Unix()),
	}, 0)
	// Window lookup needs a models cache entry.
	writeFile(t, filepath.Join(home, "models_dev_cache.json"),
		`{"deepseek":{"models":{"deepseek-v4-flash":{"limit":{"context":1000000}}}}}`)
	stubHermesProcs(t, []hermesProc{{
		pid: 42, cmdline: "hermes --tui",
		cwdFull: "/home/guillaume/code/tmon", cwd: "code/tmon",
		envHome: home,
	}})

	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil || len(recs) != 1 {
		t.Fatalf("recs=%+v err=%v", recs, err)
	}
	u := recs[0].Usage
	if u.TokensUsed != 5336 {
		t.Errorf("TokensUsed = %d, want 5336 (in+cache_read)", u.TokensUsed)
	}
	if u.WindowTokens != 1000000 {
		t.Errorf("WindowTokens = %d, want 1000000", u.WindowTokens)
	}
	if got := u.ContextPct(); got != 1 {
		t.Errorf("ContextPct = %d, want 1 (rounded from 0.53%%)", got)
	}
}

func TestHermesGatewayOnlyYieldsNoRecords(t *testing.T) {
	hermesFixtureHome(t)
	stubHermesProcs(t, []hermesProc{{
		pid: 1, cmdline: "python -m hermes_cli.main gateway run",
	}})
	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("records = %+v, want none for gateway-only", recs)
	}
}

func TestHermesCLISessionTitleProfileModel(t *testing.T) {
	home := hermesFixtureHome(t)
	writeHermesStateDB(t, home, hermesSession{
		ID: "sess1", Source: "tui", Title: "Root Cause of Gateway Auth",
		Model: "deepseek-v4-flash", CWD: "/home/u/code",
		InTokens: 1000, OutTokens: 200, StartedAt: float64(time.Now().Unix()),
	}, 0)
	stubHermesProcs(t, []hermesProc{{
		pid: 42, cmdline: "hermes --tui",
		cwdFull: "/home/u/code", cwd: "u/code",
		envHome: home,
	}})

	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("records = %+v, want 1", recs)
	}
	r := recs[0]
	if r.PID != 42 || r.Label != "Hermes" {
		t.Errorf("identity = %+v", r)
	}
	if r.Profile != "default" {
		t.Errorf("Profile = %q, want default", r.Profile)
	}
	if r.Title != "Root Cause of Gateway Auth" {
		t.Errorf("Title = %q", r.Title)
	}
	if r.Detail != "model:deepseek-v4-flash" {
		t.Errorf("Detail = %q", r.Detail)
	}
	// Context fill uses prompt-side tokens (input + cache_read), not lifetime
	// input+output — matching Hermes CLI's last_prompt_tokens semantics.
	if r.Usage.TokensUsed != 1000 {
		t.Errorf("TokensUsed = %d, want 1000 (in+cache, not in+out)", r.Usage.TokensUsed)
	}
	if r.Status != agent.StatusIdle {
		t.Errorf("Status = %s, want idle (no recent messages)", r.Status)
	}
}

// insertHermesSession adds one open session row to a fixture state.db.
func insertHermesSession(t *testing.T, home string, s hermesSession) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(
		`INSERT INTO sessions (id, source, created_source, title, model, cwd, input_tokens, output_tokens, cache_read_tokens, api_call_count, started_at, ended_at, archived)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, 0)`,
		s.ID, s.Source, s.CreatedSource, s.Title, s.Model, s.CWD, s.InTokens, s.OutTokens, s.CacheRead, s.APICalls, s.StartedAt,
	)
	if err != nil {
		t.Fatal(err)
	}
}

// Newer Hermes stores a local TUI session as source='local' with the
// creating surface in created_source. The connector must read those rows
// and must not pair a local row created by the messaging gateway.
func TestHermesLocalTUISessionPairs(t *testing.T) {
	home := hermesFixtureHome(t)
	now := float64(time.Now().Unix())
	writeHermesStateDB(t, home, hermesSession{
		ID: "gateway", Source: "local", CreatedSource: "telegram",
		Title: "Gateway chat", CWD: "/home/u/code", StartedAt: now,
	}, 0)
	insertHermesSession(t, home, hermesSession{
		ID: "tui", Source: "local", CreatedSource: "tui",
		Title: "TUI chat", Model: "deepseek-v4-flash", CWD: "/home/u/code",
		InTokens: 500, StartedAt: now - 60,
	})
	stubHermesProcs(t, []hermesProc{{
		pid: 11, cmdline: "python3 -I -c from hermes_cli.main import main --tui",
		cwdFull: "/home/u/code", cwd: "u/code", envHome: home,
	}})

	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil || len(recs) != 1 {
		t.Fatalf("recs=%+v err=%v", recs, err)
	}
	if recs[0].Title != "TUI chat" {
		t.Errorf("Title = %q, want TUI chat (source='local' + created_source='tui')", recs[0].Title)
	}
	if recs[0].Usage.TokensUsed != 500 {
		t.Errorf("TokensUsed = %d, want 500", recs[0].Usage.TokensUsed)
	}
}

// Older state.db layouts predate created_source and store the surface in
// source itself. The connector must keep working on them.
func TestHermesLegacySourceSchema(t *testing.T) {
	home := hermesFixtureHome(t)
	db, err := sql.Open("sqlite", filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE sessions (
			id TEXT PRIMARY KEY,
			source TEXT NOT NULL,
			title TEXT,
			model TEXT,
			cwd TEXT,
			input_tokens INTEGER DEFAULT 0,
			output_tokens INTEGER DEFAULT 0,
			cache_read_tokens INTEGER DEFAULT 0,
			api_call_count INTEGER DEFAULT 0,
			started_at REAL NOT NULL,
			ended_at REAL,
			archived INTEGER DEFAULT 0
		);
		CREATE TABLE messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT NOT NULL,
			role TEXT NOT NULL,
			content TEXT,
			timestamp REAL NOT NULL,
			active INTEGER DEFAULT 1
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(
		`INSERT INTO sessions (id, source, title, model, cwd, started_at) VALUES ('legacy', 'tui', 'Legacy TUI', 'm', '/home/u', ?)`,
		float64(time.Now().Unix()),
	)
	if err != nil {
		t.Fatal(err)
	}
	stubHermesProcs(t, []hermesProc{{
		pid: 12, cmdline: "hermes --tui",
		cwdFull: "/home/u", cwd: "home/u", envHome: home,
	}})

	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil || len(recs) != 1 {
		t.Fatalf("recs=%+v err=%v", recs, err)
	}
	if recs[0].Title != "Legacy TUI" {
		t.Errorf("Title = %q, want Legacy TUI (source='tui' on a pre-created_source schema)", recs[0].Title)
	}
}

func TestHermesNamedProfileFromEnv(t *testing.T) {
	home := hermesFixtureHome(t)
	coder := filepath.Join(home, "profiles", "coder")
	if err := os.MkdirAll(coder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(coder, "config.yaml"), "model:\n  default: other\n")
	writeHermesStateDB(t, coder, hermesSession{
		ID: "c1", Source: "cli", Title: "Build feature",
		Model: "gpt-test", CWD: "/work",
		InTokens: 50, OutTokens: 10, StartedAt: float64(time.Now().Unix()),
	}, 0)
	stubHermesProcs(t, []hermesProc{{
		pid: 7, cmdline: "hermes chat",
		cwdFull: "/work", envHome: coder,
	}})

	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil || len(recs) != 1 {
		t.Fatalf("recs=%+v err=%v", recs, err)
	}
	if recs[0].Profile != "coder" {
		t.Errorf("Profile = %q, want coder", recs[0].Profile)
	}
	if recs[0].Title != "Build feature" {
		t.Errorf("Title = %q", recs[0].Title)
	}
}

func TestHermesWorkingFromRecentMessage(t *testing.T) {
	home := hermesFixtureHome(t)
	now := time.Now().Unix()
	writeHermesStateDB(t, home, hermesSession{
		ID: "s", Source: "tui", Title: "Live",
		Model: "m", CWD: "/x", StartedAt: float64(now),
	}, now) // message just now
	stubHermesProcs(t, []hermesProc{{
		pid: 9, cmdline: "hermes", cwdFull: "/x", envHome: home,
	}})
	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil || len(recs) != 1 {
		t.Fatalf("recs=%+v err=%v", recs, err)
	}
	if recs[0].Status != agent.StatusWorking {
		t.Errorf("Status = %s, want working", recs[0].Status)
	}
}

func TestHermesBlockedFromApprovals(t *testing.T) {
	home := hermesFixtureHome(t)
	writeHermesStateDB(t, home, hermesSession{
		ID: "s", Source: "cli", Title: "Approve me",
		Model: "m", CWD: "/x", StartedAt: float64(time.Now().Unix()),
	}, 0)
	stubHermesProcs(t, []hermesProc{{
		pid: 3, cmdline: "hermes chat", cwdFull: "/x", envHome: home,
	}})
	cfg := hermesTestCfg(t)
	apDir := filepath.Join(cfg.HookStateDir, "hermes")
	if err := os.MkdirAll(apDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(hermesApprovalFile{Pending: map[string]hermesApprovalEntry{
		"sess-key": {
			PatternKey: "rm_rf",
			Surface:    "cli",
			HermesHome: home,
			TS:         time.Now().Unix(),
		},
	}})
	writeFile(t, filepath.Join(apDir, "approvals.json"), string(body))

	recs, err := (Hermes{}).Probe(cfg)
	if err != nil || len(recs) != 1 {
		t.Fatalf("recs=%+v err=%v", recs, err)
	}
	if recs[0].Status != agent.StatusBlocked {
		t.Errorf("Status = %s, want blocked", recs[0].Status)
	}
	if recs[0].Detail != "approval:rm_rf" {
		t.Errorf("Detail = %q", recs[0].Detail)
	}
}

func TestHermesEnabledOnConfigOnly(t *testing.T) {
	home := hermesFixtureHome(t)
	// no gateway_state.json
	if !(Hermes{}).Enabled(config.Defaults()) {
		t.Error("want enabled with config.yaml present")
	}
	_ = home
	// empty dir
	empty := t.TempDir()
	old := hermesHome
	hermesHome = func() string { return empty }
	t.Cleanup(func() { hermesHome = old })
	if (Hermes{}).Enabled(config.Defaults()) {
		t.Error("want disabled with empty home")
	}
}

func TestIsHermesGateway(t *testing.T) {
	if !isHermesGateway("python -m hermes_cli.main gateway run") {
		t.Error("expected gateway run to match")
	}
	if !isHermesGateway("/path/hermes-gateway.service") {
		t.Error("expected hermes-gateway to match")
	}
	if isHermesGateway("hermes --tui") {
		t.Error("tui should not be gateway")
	}
	if isHermesGateway("hermes chat") {
		t.Error("chat should not be gateway")
	}
}

func TestProfileNameFromHome(t *testing.T) {
	root := "/home/u/.hermes"
	if g := profileNameFromHome(root, root); g != "default" {
		t.Errorf("default = %q", g)
	}
	if g := profileNameFromHome(root+"/profiles/coder", root); g != "coder" {
		t.Errorf("coder = %q", g)
	}
}

func TestHermesConfigModel(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.yaml"), "model:\n  base_url: x\n  default: deepseek-v4-flash\n  provider: deepseek\nagent:\n  max_turns: 1\n")
	if g := hermesConfigModel(home); g != "deepseek-v4-flash" {
		t.Errorf("model = %q", g)
	}
}

func TestHermesFreshCollect(t *testing.T) {
	home := hermesFixtureHome(t)
	writeHermesStateDB(t, home, hermesSession{
		ID: "s", Source: "tui", Title: "T",
		Model: "m", CWD: "/x", InTokens: 1, StartedAt: float64(time.Now().Unix()),
	}, 0)
	stubHermesProcs(t, []hermesProc{{
		pid: 99, cmdline: "hermes", cwdFull: "/x", envHome: home,
	}})
	oldReg := Registry
	Registry = []Connector{Hermes{}}
	t.Cleanup(func() { Registry = oldReg })
	oldAlive := procAlive
	procAlive = func(pid int) bool { return true }
	t.Cleanup(func() { procAlive = oldAlive })

	got := Collect(hermesTestCfg(t), time.Now())
	if len(got) != 1 || got[0].Title != "T" || got[0].Profile != "default" {
		t.Fatalf("collect = %+v", got)
	}
}

// Stale open state.db rows with a different CWD must not steal the live
// process's title (repro: new TUI in ~/code/tmon vs old "Gateway Auth" session).
func TestHermesStaleSessionCWDMismatchNoTitle(t *testing.T) {
	home := hermesFixtureHome(t)
	writeHermesStateDB(t, home, hermesSession{
		ID: "old", Source: "tui", Title: "Root Cause of Gateway Auth Failure",
		Model: "deepseek-v4-flash", CWD: "/home/u",
		InTokens: 100, OutTokens: 50, StartedAt: float64(time.Now().Add(-48 * time.Hour).Unix()),
	}, 0)
	stubHermesProcs(t, []hermesProc{{
		pid: 42, cmdline: "hermes --tui",
		cwdFull: "/home/u/code/tmon", cwd: "code/tmon",
		envHome: home,
	}})

	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("records = %+v, want 1", recs)
	}
	r := recs[0]
	if r.Title != "" {
		t.Errorf("Title = %q, want empty (stale session must not pair)", r.Title)
	}
	if r.CWD != "code/tmon" {
		t.Errorf("CWD = %q, want process cwd code/tmon (not stale session cwd)", r.CWD)
	}
	// Model may still come from config.yaml when no session is paired.
	if r.Detail != "model:deepseek-v4-flash" {
		t.Errorf("Detail = %q, want model from config fallback", r.Detail)
	}
}

// A freshly opened TUI has no state.db session row yet — Hermes persists the
// row lazily on the first prompt (see _ensure_session_db_row). The connector
// must still report the configured model's context window at 0% used so the
// popup shows the usage bar instead of "context: ?".
func TestHermesFreshTUIReportsEmptyUsageBar(t *testing.T) {
	home := hermesFixtureHome(t)
	// A distinct model so the package-level window cache stays isolated.
	writeFile(t, filepath.Join(home, "config.yaml"), "model:\n  default: fresh-model\n")
	writeFile(t, filepath.Join(home, "models_dev_cache.json"),
		`{"p": {"id": "p", "models": {"fresh-model": {"id": "fresh-model", "limit": {"context": 500000}}}}}`)
	// No state.db: the fresh TUI has no session row to pair with.
	stubHermesProcs(t, []hermesProc{{
		pid: 42, cmdline: "hermes --tui",
		cwdFull: "/home/u/code/tmon", cwd: "code/tmon",
		envHome: home,
	}})

	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("records = %+v, want 1", recs)
	}
	r := recs[0]
	if r.Usage.TokensUsed != 0 || r.Usage.WindowTokens != 500000 {
		t.Errorf("Usage = %+v, want 0/500000 (empty bar on the model's window)", r.Usage)
	}
	if r.Detail != "model:fresh-model" {
		t.Errorf("Detail = %q, want config model fallback", r.Detail)
	}
}

func TestPairHermesSessionByCWD(t *testing.T) {
	sessions := []hermesSession{
		{ID: "a", Title: "Wrong", CWD: "/home/u"},
		{ID: "b", Title: "Right", CWD: "/home/u/code/tmon"},
	}
	p := hermesProc{cwdFull: "/home/u/code/tmon", cwd: "code/tmon"}
	got := pairHermesSession(p, "", sessions, 1)
	if got == nil || got.Title != "Right" {
		t.Fatalf("got %+v, want Right by CWD", got)
	}
}

func TestPairHermesSessionNoGuessOnCWDMismatch(t *testing.T) {
	sessions := []hermesSession{
		{ID: "stale", Title: "Gateway Auth Failure", CWD: "/home/u"},
	}
	p := hermesProc{cwdFull: "/home/u/code/tmon", cwd: "code/tmon"}
	if got := pairHermesSession(p, "", sessions, 1); got != nil {
		t.Fatalf("got %+v, want nil when CWD mismatches", got)
	}
}

func TestPairHermesSessionSoleEmptyCWDFallback(t *testing.T) {
	sessions := []hermesSession{
		{ID: "only", Title: "Solo", CWD: ""},
	}
	p := hermesProc{cwdFull: "/work", cwd: "work"}
	got := pairHermesSession(p, "", sessions, 1)
	if got == nil || got.Title != "Solo" {
		t.Fatalf("got %+v, want Solo (sole open session, no recorded CWD)", got)
	}
	// Multiple live PIDs: never guess even with empty CWD.
	if got := pairHermesSession(p, "", sessions, 2); got != nil {
		t.Fatalf("got %+v, want nil when multiple PIDs and no CWD match", got)
	}
}

func TestPairHermesSessionSkipsStaleCWDSession(t *testing.T) {
	// The exact bug shape: a fresh TUI (started now) in a directory where an
	// abandoned open row (started days ago) shares the cwd. The row must not
	// pair — the fresh TUI has no row of its own until the first prompt.
	now := time.Now().Unix()
	sessions := []hermesSession{
		{ID: "old", Title: "Root Cause of Gateway Auth Failure", CWD: "/home/u",
			InTokens: 22498, CacheRead: 740992, APICalls: 31, StartedAt: float64(now - 5*24*3600)},
	}
	p := hermesProc{cwdFull: "/home/u", cwd: "home/u", startedAt: now}
	if got := pairHermesSession(p, "", sessions, 1); got != nil {
		t.Fatalf("got %+v, want nil (stale CWD-matched row must not pair)", got)
	}
}

func TestPairHermesSessionKeepsFreshCWDSession(t *testing.T) {
	now := time.Now().Unix()
	sessions := []hermesSession{
		{ID: "fresh", Title: "Right", CWD: "/home/u", StartedAt: float64(now - 30)},
		{ID: "older", Title: "Wrong", CWD: "/home/u", StartedAt: float64(now - 2*24*3600)},
	}
	p := hermesProc{cwdFull: "/home/u", cwd: "home/u", startedAt: now - 60}
	got := pairHermesSession(p, "", sessions, 1)
	if got == nil || got.Title != "Right" {
		t.Fatalf("got %+v, want the fresh row (started within the skew), not the stale one", got)
	}
}

func TestPairHermesSessionUnknownStartNeverStale(t *testing.T) {
	// When the process start time cannot be read (startedAt 0), the guard is
	// disabled: an old CWD-matched row still pairs, so platforms without
	// process start times behave exactly as before.
	now := time.Now().Unix()
	sessions := []hermesSession{
		{ID: "old", Title: "Old but only candidate", CWD: "/home/u",
			StartedAt: float64(now - 5*24*3600)},
	}
	p := hermesProc{cwdFull: "/home/u", cwd: "home/u"} // startedAt 0
	if got := pairHermesSession(p, "", sessions, 1); got == nil || got.Title != "Old but only candidate" {
		t.Fatalf("got %+v, want pairing when the process start time is unknown", got)
	}
}

func TestHermesStaleSession(t *testing.T) {
	now := float64(time.Now().Unix())
	cases := []struct {
		name      string
		s         hermesSession
		procStart int64
		want      bool
	}{
		{"row much older than process", hermesSession{StartedAt: now - 3600}, int64(now), true},
		{"row just before process (within skew)", hermesSession{StartedAt: now - 30}, int64(now), false},
		{"row after process", hermesSession{StartedAt: now + 10}, int64(now), false},
		{"unknown process start", hermesSession{StartedAt: now - 3600}, 0, false},
		{"unknown row start", hermesSession{StartedAt: 0}, int64(now), false},
	}
	for _, c := range cases {
		if got := hermesStaleSession(c.s, c.procStart); got != c.want {
			t.Errorf("%s: hermesStaleSession = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestHermesFreshTUIStaleCWDSessionUnpaired(t *testing.T) {
	// End to end: a fresh TUI process (started now) shares a cwd with an
	// abandoned open row (started days ago). The row must not pair; the
	// record falls through to the empty-bar path with the model window.
	// A unique model keeps the package-level window cache isolated.
	home := hermesFixtureHome(t)
	writeFile(t, filepath.Join(home, "config.yaml"), "model:\n  default: stale-guard-model\n")
	writeFile(t, filepath.Join(home, "models_dev_cache.json"),
		`{"p": {"id": "p", "models": {"stale-guard-model": {"id": "stale-guard-model", "limit": {"context": 500000}}}}}`)
	writeHermesStateDB(t, home, hermesSession{
		ID: "old", Source: "tui", Title: "Root Cause of Gateway Auth Failure",
		Model: "stale-guard-model", CWD: "/home/u",
		InTokens: 100, OutTokens: 50, StartedAt: float64(time.Now().Add(-5 * 24 * time.Hour).Unix()),
	}, 0)
	stubHermesProcs(t, []hermesProc{{
		pid: 42, cmdline: "hermes --tui",
		cwdFull: "/home/u", cwd: "home/u",
		envHome:   home,
		startedAt: time.Now().Unix(),
	}})

	recs, err := (Hermes{}).Probe(hermesTestCfg(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("records = %+v, want 1", recs)
	}
	r := recs[0]
	if r.Title != "" {
		t.Errorf("Title = %q, want empty (stale session must not pair)", r.Title)
	}
	if r.Usage.TokensUsed != 0 || r.Usage.WindowTokens != 500000 {
		t.Errorf("Usage = %+v, want 0/500000 (empty bar on the model's window)", r.Usage)
	}
	if r.Detail != "model:stale-guard-model" {
		t.Errorf("Detail = %q, want model from config fallback", r.Detail)
	}
}
