// opencode.go — OpenCode connector (HOOKS tier).
//
// OpenCode's hook mechanism is plugins, not shell hooks: `tmon hooks
// install opencode` writes one passive-observer plugin
// (~/.config/opencode/plugins/tmon-opencode.ts) that OpenCode auto-loads.
// The plugin writes one JSON state file per session under
// <state>/hooks/opencode/ on every lifecycle event — the same files the
// shared machinery in hookstate.go reads back, paired with running
// opencode processes by working directory.
//
// The plugin also records the latest assistant-message token snapshot and
// the model it ran, so each record carries context usage; the context
// window for the model is looked up here (best-effort, like Claude's).
package connector

import (
	"strings"

	"github.com/guillaumemeyer/tmon/internal/config"
)

// OpenCode reads OpenCode plugin hook state written by the installed
// tmon-opencode.ts plugin.
type OpenCode struct{}

func (OpenCode) Name() string { return "opencode" }

// Enabled reports whether any opencode hook state has been written.
func (OpenCode) Enabled(cfg config.Config) bool {
	return hookDirExists(cfg, "opencode")
}

// Probe returns one record per live opencode session with fresh hook
// state, with the context window sized from the recorded model.
func (OpenCode) Probe(cfg config.Config) ([]Record, error) {
	recs, err := pairHookSessions(cfg, "opencode", "OpenCode")
	if err != nil {
		return nil, err
	}
	for i := range recs {
		recs[i].Usage.WindowTokens = opencodeContextWindow(recs[i].Model)
	}
	return recs, nil
}

// opencodeContextWindows maps known OpenCode model ids to their context
// window size. Best-effort and deliberately small, mirroring
// claudeContextWindows: unknown models yield 0 (no percentage), and the
// dashboard falls back to tokens-only.
var opencodeContextWindows = []struct {
	prefix string
	window int64
}{
	{"claude-sonnet-4-5", 1000000},
	{"claude-sonnet-4", 1000000},
	{"claude-opus", 200000},
	{"claude-haiku", 200000},
	{"claude-sonnet", 200000},
	{"gpt-5", 400000},
	{"gpt-4.1", 1000000},
	{"gpt-4o", 128000},
	{"deepseek", 128000},
	{"qwen3", 131072},
	{"gemini-2.5", 1000000},
	{"gemini-2.0", 1000000},
}

// opencodeContextWindow looks up a model's context window by longest known
// prefix; 0 when unknown.
func opencodeContextWindow(model string) int64 {
	for _, e := range opencodeContextWindows {
		if strings.HasPrefix(model, e.prefix) {
			return e.window
		}
	}
	return 0
}
