package tui

import (
	"strconv"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestSettingsDialogShowsEveryKeyAtSupportedWidths(t *testing.T) {
	for _, width := range []int{50, 80, 150} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			m := applySettingsInput(testModel(width, 24), tea.KeyMsg{Type: tea.KeyF9})
			lines := screen(m)
			want := map[string]string{
				"Theme":                  "↑/↓",
				"Close finished workers": "Tab",
				"macOS notifications":    "Ctrl+N",
				"Sounds":                 "Ctrl+S",
			}
			for row, key := range want {
				found := false
				for _, line := range lines {
					if strings.Contains(line, row) {
						found = true
						if !strings.Contains(line, key) || strings.Contains(line, "…") {
							t.Fatalf("row %q lacks its key %q or is truncated: %q", row, key, line)
						}
					}
				}
				if !found {
					t.Fatalf("screen lacks row %q", row)
				}
			}
			find(t, m, "Enter save · Esc cancel")
		})
	}
}

func TestClickingTheConfirmHintSavesOrCancels(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
	open := func() model {
		m := applySettingsInput(testModel(80, 24), discoverMessage{})
		return applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	}

	m := open()
	x, y := find(t, m, "Esc cancel")
	if m = click(m, x+len("Esc cancel")-1, y); m.settingsDialog != nil {
		t.Fatal("a click on Esc cancel left the dialog open")
	}

	m = open()
	x, y = find(t, m, "Enter save · Esc cancel")
	if m = click(m, x+len("Enter save "), y); m.settingsDialog == nil {
		t.Fatal("a click on the separator closed the dialog")
	}
}

func TestKeyHelpListsThePreferencesKeys(t *testing.T) {
	m := testModel(100, 120)
	m.openHelp()
	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"Preferences dialog", "auto-close", "notifications", "sounds"} {
		if !strings.Contains(text, want) {
			t.Fatalf("help lacks %q:\n%s", want, text)
		}
	}
}
