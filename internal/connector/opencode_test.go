package connector

import (
	"path/filepath"
	"strconv"
	"testing"

	"github.com/guillaumemeyer/tmon/internal/agent"
	"github.com/guillaumemeyer/tmon/internal/config"
)

// opencodeCfg returns a config whose state and hook dirs point at temp dirs.
func opencodeCfg(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Defaults()
	cfg.StateDir = t.TempDir()
	cfg.HookStateDir = filepath.Join(cfg.StateDir, "hooks")
	return cfg
}

// writeOpenCodeHook writes one plugin state file, mirroring the JSON the
// tmon-opencode.ts plugin emits (status/detail/cwd plus the optional
// tokens/model/title enrichment).
func writeOpenCodeHook(t *testing.T, cfg config.Config, sessionID, status, detail, cwd string) {
	t.Helper()
	writeFile(t, filepath.Join(cfg.HookStateDir, "opencode", sessionID+".json"),
		`{"status":"`+status+`","detail":"`+detail+`","cwd":"`+cwd+`"}`)
}

func writeOpenCodeHookUsage(t *testing.T, cfg config.Config, sessionID, cwd string, tokens int64, model string) {
	t.Helper()
	writeFile(t, filepath.Join(cfg.HookStateDir, "opencode", sessionID+".json"),
		`{"status":"idle","detail":"turn-complete","cwd":"`+cwd+`","tokens":`+strconv.FormatInt(tokens, 10)+`,"model":"`+model+`"}`)
}

// stubOpenCodeAgents overrides the process-table seam.
func stubOpenCodeAgents(t *testing.T, byCWD map[string]int) {
	t.Helper()
	old := runningByCWD
	runningByCWD = func(label string) map[string]int {
		if label != "OpenCode" {
			return nil
		}
		return byCWD
	}
	t.Cleanup(func() { runningByCWD = old })
}

func TestOpenCodePairsSessionToProcessByCWD(t *testing.T) {
	cfg := opencodeCfg(t)
	writeOpenCodeHook(t, cfg, "s1", "working", "tool:bash", "/home/guillaume/code/tmon")
	writeOpenCodeHookUsage(t, cfg, "s2", "/home/guillaume/code/blog", 52367, "claude-sonnet-4-5")
	stubOpenCodeAgents(t, map[string]int{"code/tmon": 4242, "code/blog": 4243})

	recs, err := (OpenCode{}).Probe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("records = %+v, want 2", recs)
	}
	var work, idle *Record
	for i := range recs {
		switch recs[i].PID {
		case 4242:
			work = &recs[i]
		case 4243:
			idle = &recs[i]
		}
	}
	if work == nil || work.Status != agent.StatusWorking || work.Detail != "tool:bash" {
		t.Errorf("working record = %+v, want 4242 OpenCode working tool:bash", work)
	}
	if idle == nil {
		t.Fatal("no record for the usage session")
	}
	if idle.Model != "claude-sonnet-4-5" {
		t.Errorf("Model = %q, want claude-sonnet-4-5", idle.Model)
	}
	if idle.Usage.TokensUsed != 52367 {
		t.Errorf("TokensUsed = %d, want 52367", idle.Usage.TokensUsed)
	}
	// The window comes from the model lookup (1M for claude-sonnet-4-5).
	if idle.Usage.WindowTokens != 1000000 {
		t.Errorf("WindowTokens = %d, want 1000000", idle.Usage.WindowTokens)
	}
}

func TestOpenCodeSkipsSessionWithoutProcess(t *testing.T) {
	cfg := opencodeCfg(t)
	writeOpenCodeHook(t, cfg, "s1", "working", "tool:bash", "/home/guillaume/code/tmon")
	stubOpenCodeAgents(t, map[string]int{}) // opencode not running

	recs, err := (OpenCode{}).Probe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("records = %+v, want none (no opencode process)", recs)
	}
}

func TestOpenCodeIgnoresMalformedFiles(t *testing.T) {
	cfg := opencodeCfg(t)
	writeOpenCodeHook(t, cfg, "good", "blocked", "waiting:permission", "/home/guillaume/code/tmon")
	writeFile(t, filepath.Join(cfg.HookStateDir, "opencode", "garbage.json"), "not json")
	writeFile(t, filepath.Join(cfg.HookStateDir, "opencode", "bad-status.json"),
		`{"status":"warp","detail":"x","cwd":"/x"}`)
	stubOpenCodeAgents(t, map[string]int{"code/tmon": 4242, "x": 4243})

	recs, err := (OpenCode{}).Probe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Status != agent.StatusBlocked {
		t.Fatalf("records = %+v, want only the valid blocked session", recs)
	}
}

// TestOpenCodeUnknownModelTokensOnly verifies an unknown model yields zero
// WindowTokens: the dashboard then shows tokens without a context %.
func TestOpenCodeUnknownModelTokensOnly(t *testing.T) {
	cfg := opencodeCfg(t)
	writeOpenCodeHookUsage(t, cfg, "s1", "/home/guillaume/code/tmon", 1000, "some-future-model")
	stubOpenCodeAgents(t, map[string]int{"code/tmon": 4242})

	recs, err := (OpenCode{}).Probe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("records = %+v, want 1", recs)
	}
	if recs[0].Usage.TokensUsed != 1000 {
		t.Errorf("TokensUsed = %d, want 1000", recs[0].Usage.TokensUsed)
	}
	if recs[0].Usage.WindowTokens != 0 {
		t.Errorf("WindowTokens = %d, want 0 for unknown model", recs[0].Usage.WindowTokens)
	}
}

func TestOpenCodeContextWindow(t *testing.T) {
	cases := map[string]int64{
		"claude-sonnet-4-5":      1000000,
		"gpt-5":                  400000,
		"deepseek/deepseek-chat": 128000,
		"qwen3-coder":            131072,
		"gemini-2.5-pro":         1000000,
		"":                       0,
		"future-model-9":         0,
	}
	for model, want := range cases {
		if got := opencodeContextWindow(model); got != want {
			t.Errorf("opencodeContextWindow(%q) = %d, want %d", model, got, want)
		}
	}
}
