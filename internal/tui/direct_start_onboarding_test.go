package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestEmptyProfileShowsBothStartPathsAndPreviewWarning(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {110, 30}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
			m := startModel(t.Context(), "", nil)
			m.executable = "/a long installation directory with spaces/bin/better-orchestrator"
			m.keys = keyNotation{mac: true}
			resized, _ := m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			m = resized.(model)
			discovered, _ := m.Update(m.discover())
			m = discovered.(model)

			view := strings.Join(screen(m), "\n")
			for _, want := range []string{
				"Direct CLI", "Codex works without Claude Code or MCP.", "codex login", "copilot login", "Coordinator:", "Workers:",
				"Optional chat · MCP", "Copy Claude Code command", "Offline demo · better-orchestrator demo",
				"Preview shows settings without a worker or model request.",
				"Remove --preview to start and use your subscription or API billing.",
				"Codex can also read files outside this project.",
				`--runtime codex --role writing`, `--repo "$PWD"`, `--check "test -s HELLO.md"`,
				`--task "Write HELLO.md and commit it"`,
			} {
				if !strings.Contains(view, want) {
					t.Errorf("missing %q in:\n%s", want, view)
				}
			}
			warning := strings.Index(view, "Codex can also read files")
			example := strings.Index(view, "start --preview")
			if warning < 0 || example < 0 || warning >= example {
				t.Errorf("the warning must precede the command:\n%s", view)
			}
		})
	}
}

func TestNarrowEmptyProfileScrollsToPrivateSessionHelp(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", t.TempDir())
	m := startModel(t.Context(), "", nil)
	m.width, m.height = 50, 20
	m.discovered = true
	m.inboxOpen = true
	find(t, m, "↑/↓ scroll setup")
	_, before := find(t, m, "Copy Claude Code command")
	m, _ = pressKeyType(m, tea.KeyDown)
	if _, after := find(t, m, "Copy Claude Code command"); after != before-1 {
		t.Fatalf("Down moved the copy hint from row %d to %d, want %d", before, after, before-1)
	}
	for _, key := range []tea.KeyType{tea.KeyPgDown, tea.KeyPgDown, tea.KeyPgDown} {
		var cmd tea.Cmd
		m, cmd = pressKeyType(m, key)
		if cmd != nil {
			t.Fatalf("scrolling scheduled work for %v", key)
		}
	}
	find(t, m, "For a private session, use mcp alone.")
	for range 3 {
		m, _ = pressKeyType(m, tea.KeyPgUp)
	}
	find(t, m, "Direct CLI")
}

func TestPreviewNamesTheRunningExecutableOutsidePath(t *testing.T) {
	m := startModel(t.Context(), "", nil)
	m.executable = "/a local checkout/bin/better-orchestrator"
	view := strings.Join(m.setupLines(100), "\n")
	if !strings.Contains(view, "BO_BIN='/a local checkout/bin/better-orchestrator'") ||
		!strings.Contains(view, `"$BO_BIN" start --preview`) {
		t.Errorf("cannot run the preview outside PATH:\n%s", view)
	}
}
