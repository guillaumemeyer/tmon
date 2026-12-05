package detect

import "testing"

// TestMatchLabel is the regression safety net the bash plugin never had.
// Every cmdline is run through the real signature table; positives must
// resolve to the expected label, negatives must resolve to "".
func TestMatchLabel(t *testing.T) {
	positives := map[string]string{
		// Grok
		"grok":                                "Grok",
		"grok build --refactor":               "Grok",
		"/home/me/.grok-build/bin/grok build": "Grok",
		"grok-agent --task refactor":          "Grok",
		// Claude
		"claude":                     "Claude",
		"claude code":                "Claude",
		"claude --resume":            "Claude",
		"/home/me/.local/bin/claude": "Claude", // path-invoked claude binary
		"node /usr/lib/node_modules/@anthropic-ai/claude-code/cli.js": "Claude",
		"/opt/claude-code/cli.js":                                     "Claude",
		"claude-agent":                                                "Claude",
		// Codex
		"codex":                "Codex",
		"codex chat":           "Codex",
		"codex agent":          "Codex",
		"/opt/codex-cli/codex": "Codex", // the /codex-cli/ pattern needs slashes
		// Cursor
		"cursor agent --yolo":   "Cursor",
		"/opt/cursor-agent/run": "Cursor",
		// Cline
		"cline":          "Cline",
		"cline agent":    "Cline",
		"/usr/bin/cline": "Cline",
		// Aider
		"aider":                    "Aider",
		"aider --model sonnet":     "Aider",
		"python3 -m aider --watch": "Aider",
		// Copilot
		"copilot agent": "Copilot",
		"copilot-agent": "Copilot",
		// CodeBuddy
		"codebuddy":                    "CodeBuddy",
		"codebuddy agent":              "CodeBuddy",
		"/opt/codebuddy/bin/codebuddy": "CodeBuddy",
		// Windsurf
		"windsurf":               "Windsurf",
		"windsurf agent":         "Windsurf",
		"/opt/windsurf/launcher": "Windsurf",
		// Hermes
		"hermes":                    "Hermes",
		"hermes agent --task plan":  "Hermes",
		"/usr/local/bin/hermes run": "Hermes",
		// Bundled Python launcher: argv[0] is python3, the marker lives in
		// the inlined -c script.
		"/home/u/.hermes/tools/python-3/bin/python3 -I -c from hermes_cli.main import main --tui --tui": "Hermes",
		"python3 -I -c import hermes_cli.main": "Hermes",
		// OpenClaw
		"openclaw":                  "OpenClaw",
		"openclaw chat":             "OpenClaw",
		"openclaw agent":            "OpenClaw",
		"openclaw gateway":          "OpenClaw",
		"openclaw-gateway":          "OpenClaw",
		"/usr/bin/openclaw-gateway": "OpenClaw",
		// Prime
		"prime-agent":               "Prime",
		"prime-agent --interactive": "Prime",
		"prime-agent --version":     "Prime",
		// OpenCode
		"opencode":                        "OpenCode",
		"opencode run":                    "OpenCode",
		"/home/me/.opencode/bin/opencode": "OpenCode", // path-invoked binary
		"/usr/local/bin/opencode serve":   "OpenCode",
		"opencode tui --agent plan":       "OpenCode",
	}

	for cmdline, want := range positives {
		if got := MatchLabel(cmdline); got != want {
			t.Errorf("MatchLabel(%q) = %q, want %q", cmdline, got, want)
		}
	}

	// Close negatives: things that look agent-adjacent but must NOT match.
	// Note: "cat claude-code.txt" is intentionally NOT here — the unanchored
	// `claude-code` signature matches it, a faithful (if imperfect) port of
	// the bash plugin's behavior.
	negatives := []string{
		"grokking through the code", // no space/end after "grok"
		"claudette",                 // not "claude"
		"codexing",                  // no space/end after "codex"
		"aiderr",                    // no space/end after "aider"
		"codebuddying",              // no space/end after "codebuddy"
		"windsurfer",                // no space/end after "windsurf"
		"hermes-agent",              // hyphenated form isn't in the table
		"prime-agentx",              // no space/end after "prime-agent"
		"notprime-agent",            // no start anchor before "prime-agent"
		"opencoding",                // no space/end after "opencode"
		"myopencode",                // no start/slash anchor before "opencode"
		"grep opencode",             // "opencode" mid-string without a slash anchor
		"claudecode",                // no hyphen, no anchors
		"codex-cli",                 // bare word: /codex-cli/ needs slashes
		"/usr/bin/grok run",         // "grok run" isn't a hyphenated form
		"grep claude",               // no start/slash anchor before "claude"
		"node server.js",            // unrelated node process
		"tmux",                      // obviously not an agent
		"CLAUDE",                    // detection is case-sensitive, like bash
		"python3 -c from acp_adapter.entry import main", // Hermes ACP adapter, not a CLI/TUI
	}
	for _, cmdline := range negatives {
		if got := MatchLabel(cmdline); got != "" {
			t.Errorf("MatchLabel(%q) = %q, want no match", cmdline, got)
		}
	}
}

// TestSignaturesCompile guards against a typo breaking the table at runtime:
// every entry must already be a valid regexp (they're compiled at init).
func TestSignaturesCompile(t *testing.T) {
	if len(Signatures) == 0 {
		t.Fatal("signature table is empty")
	}
	seen := map[string]bool{}
	for _, s := range Signatures {
		if s.Label == "" {
			t.Error("signature with empty label")
		}
		if seen[s.Re.String()] {
			t.Errorf("duplicate pattern %q", s.Re.String())
		}
		seen[s.Re.String()] = true
	}
}
