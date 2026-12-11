package buildinfo

import "testing"

func TestReconnectHintNamesTheStepOfTheMeasuredClient(t *testing.T) {
	for _, test := range []struct {
		client string
		want   string
	}{
		{"claude-code", "reconnect this session (/mcp → Reconnect) to load the new tools"},
		{"codex-mcp-client", "restart the session to load the new tools"},
		{"", "restart the session to load the new tools"},
		{"some-other-client", "restart the session to load the new tools"},
	} {
		if got := ReconnectHint(test.client); got != test.want {
			t.Errorf("ReconnectHint(%q) = %q, want %q", test.client, got, test.want)
		}
	}
}

func TestHarnessHintsListsEachRegisteredHarnessAndEndsWithTheFallback(t *testing.T) {
	got := HarnessHints([]string{HarnessCopilot, HarnessClaudeCode, HarnessCodex, "unknown"})
	want := "In Claude Code, reconnect this session (/mcp → Reconnect). In Codex, restart the session. In Copilot CLI, restart the session. In any other client, restart the session."
	if got != want {
		t.Errorf("HarnessHints = %q, want %q", got, want)
	}
	if got := HarnessHints(nil); got != "In any client, restart the session." {
		t.Errorf("HarnessHints(nil) = %q", got)
	}
}
