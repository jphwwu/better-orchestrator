package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestDemoRendersEachScene(t *testing.T) {
	down := tea.KeyMsg{Type: tea.KeyDown}
	for _, scene := range []struct {
		name string
		keys []tea.KeyMsg
		want []string
	}{
		{"watch", nil, []string{"Quick start", "0:42", "A small API for tracking shipments."}},
		{"answer", []tea.KeyMsg{down, {Type: tea.KeyF4}}, []string{"Worker question · Test scan", "Which command should the Quick Start show?"}},
		{"result", []tea.KeyMsg{down, down}, []string{"Worker reply · unread", "Committed the change on the worker branch.", "Check · passed"}},
		{"keys", []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune{'?'}}}, []string{"All keys", "Select a worker"}},
	} {
		t.Run(scene.name, func(t *testing.T) {
			m := newDemoModel(t.Context())
			m = stepDemo(t, m, tea.WindowSizeMsg{Width: 120, Height: 34})
			for _, key := range scene.keys {
				m = stepDemo(t, m, key)
			}

			rendered := ansi.Strip(m.View())
			for _, text := range scene.want {
				if !strings.Contains(rendered, text) {
					t.Errorf("missing %q in the rendered scene:\n%s", text, rendered)
				}
			}

			for _, private := range []string{"/Users/", "/home/", "/private/", ".better-orchestrator"} {
				if strings.Contains(rendered, private) {
					t.Errorf("demo contains a private path: %q", private)
				}
			}
		})
	}
}

func TestDemoDoesNotUseTheServiceOrSaveSettings(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, "state")
	t.Setenv("HOME", home)
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", state)
	m := newDemoModel(t.Context())
	if m.Init() != nil || m.client != nil || m.settingsError != nil {
		t.Fatal("demo initialized a service or loaded settings")
	}
	if m.theme().id != local.ThemeAuto || m.keys != currentNotation() {
		t.Fatal("demo must start with the default theme and platform keys")
	}

	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyF10})
	find(t, m, "Branch better-orchestrator/demo-docs")
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	find(t, m, demoActionNotice)
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyEsc})

	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyF2})
	if m.workerGrouping() != local.GroupByRun {
		t.Fatal("demo did not switch grouping in memory")
	}
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyCtrlL})
	if !m.inboxShown() {
		t.Fatal("demo did not open the Inbox")
	}
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyCtrlL})
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyF9})
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyDown})
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.theme().id != local.ThemeMidnight {
		t.Fatal("demo did not apply preferences in memory")
	}

	for _, path := range []string{state, filepath.Join(home, ".better-orchestrator")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("demo created a state directory or could not inspect its absence: %s (%v)", path, err)
		}
	}

	_, quit := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if quit == nil {
		t.Fatal("Ctrl+C did not quit the demo")
	}
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("Ctrl+C returned a command other than quit")
	}
}

func TestDemoShowsANoteForServiceActions(t *testing.T) {
	m := newDemoModel(t.Context())
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Continue")})
	for _, key := range []tea.KeyType{tea.KeyEnter, tea.KeyCtrlK, tea.KeyF1, tea.KeyCtrlY} {
		m = stepDemo(t, m, tea.KeyMsg{Type: key})
		find(t, m, demoActionNotice)
	}

	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyDown})
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyF4})
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	find(t, m, demoActionNotice)
	find(t, m, "Worker question")

	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyTab})
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyF4})
	m = stepDemo(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	find(t, m, demoActionNotice)
	find(t, m, "Review approval")
}

func stepDemo(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	next, cmd := m.Update(msg)
	if cmd != nil {
		t.Fatalf("demo unexpectedly scheduled a command for %v", msg)
	}
	return next.(model)
}
