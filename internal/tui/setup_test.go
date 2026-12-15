package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestEmptyProfileShowsSetupAt80Columns(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
	m := startModel(t.Context(), "", nil)
	m.discovered = true
	m.executable = "/a long installation directory with spaces/bin/better-orchestrator"
	view := strings.Join(screen(m), "\n")
	for _, want := range []string{
		"No running sessions yet", "coordinating agent", "first task",
		"claude mcp add --scope user better-orchestrator --", "mcp --shared",
		"Copy Claude Code command", "Codex", "better-orchestrator doctor",
		"better-orchestrator demo", "list --all", "CLI cannot control private workers",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q in:\n%s", want, view)
		}
	}
}

func TestEmptyProfileCopiesTheFullSharedRegistration(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
	m := startModel(t.Context(), "", nil)
	m.width, m.height = 50, 20
	m.discovered = true
	m.executable = "/a long installation directory with spaces/bin/better-orchestrator"
	var copied []string
	m.clipboard = fakeClipboard(&copied, false, nil)
	find(t, m, "Copy Claude Code command")

	for _, key := range []tea.KeyType{tea.KeyEnter, tea.KeyCtrlS, tea.KeyCtrlB} {
		var cmd tea.Cmd
		m, cmd = pressKeyType(m, key)
		if cmd != nil {
			t.Fatalf("key %v scheduled work in the empty state", key)
		}
	}
	m = copyReply(t, m)
	want := "claude mcp add --scope user better-orchestrator -- '/a long installation directory with spaces/bin/better-orchestrator' mcp --shared"
	if !slices.Equal(copied, []string{want}) {
		t.Errorf("copied %q, want %q", copied, want)
	}
	find(t, m, "Claude Code command copied")
}
