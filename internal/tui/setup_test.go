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
	initial := strings.Join(screen(m), "\n")
	for _, want := range []string{
		"No running sessions yet", "Optional chat", "Copy Claude Code command",
		"better-orchestrator demo",
	} {
		if !strings.Contains(initial, want) {
			t.Errorf("missing %q in:\n%s", want, initial)
		}
	}
	m, _ = pressKeyType(m, tea.KeyPgDown)
	view := strings.Join(screen(m), "\n")
	for _, want := range []string{
		"coordinating agent", "first task", "claude mcp add --scope user better-orchestrator --", "mcp --shared",
		"better-orchestrator doctor", "list --all", "CLI cannot control private workers",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q in:\n%s", want, view)
		}
	}
}

func TestEmptyProfileShowsPlatformSpecificExample(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
	m := startModel(t.Context(), "", nil)
	m.discovered = true

	for _, platform := range []struct {
		mac           bool
		want, without []string
	}{
		{true, []string{`--check "test -s HELLO.md"`, "F10: diff and check"}, nil},
		{false, []string{"Copilot CLI workers and --check need macOS"}, []string{`--check "test`}},
	} {
		m.keys = keyNotation{mac: platform.mac}
		view := strings.Join(screen(m), "\n")
		for _, want := range append([]string{`--task "Write HELLO.md and commit it"`}, platform.want...) {
			if !strings.Contains(view, want) {
				t.Errorf("mac %v: missing %q in:\n%s", platform.mac, want, view)
			}
		}
		for _, unwanted := range platform.without {
			if strings.Contains(view, unwanted) {
				t.Errorf("mac %v: unexpected %q in:\n%s", platform.mac, unwanted, view)
			}
		}
	}
}

func TestEmptyProfileKeepsRolesAndSignInOnACompactScreen(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
	m := startModel(t.Context(), "", nil)
	m.width, m.height = 50, 20
	m.discovered = true
	for _, want := range []string{"Coordinator", "Workers", "Optional chat", "codex login", "copilot login", "better-orchestrator demo", "Copy Claude Code command"} {
		find(t, m, want)
	}
	m, _ = pressKeyType(m, tea.KeyPgDown)
	find(t, m, "copilot login")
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
