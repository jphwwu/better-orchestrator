package tui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/muesli/termenv"
)

func TestSettingsDialogSavesAtSupportedWidths(t *testing.T) {
	for _, width := range []int{80, 50} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state")
			t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
			m := testModel(width, 24)
			m.data.Workers[0].Status = "awaiting approval"
			request := m.data.Requests["r2"]
			request.Approvals = []core.Approval{{
				ID: "approval_1", State: "pending", Sequence: 1,
				Operation: codex.Operation{Kind: "command", Command: "go test ./..."},
			}}
			m.data.Requests["r2"] = request

			find(t, m, "F4 review")
			footerButtonPosition(t, m, "help")

			m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
			find(t, m, "Context warning (%)")
			find(t, m, "› 80")

			m = editSettingsThreshold(m, "65")
			m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})
			m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
			find(t, m, "› 65")

			m = editSettingsThreshold(m, "0")
			x, y := find(t, m, "Enter save")
			m = applySettingsInput(m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			footerButtonPosition(t, m, "help")

			// A separate TUI refreshes the same account settings.
			reader := applySettingsInput(testModel(width, 24), discoverMessage{})
			reader = applySettingsInput(reader, tea.KeyMsg{Type: tea.KeyF9})
			find(t, reader, "› 0")

			file := filepath.Join(root, "settings.json")
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("settings file mode = %04o, want 0600", info.Mode().Perm())
			}
		})
	}
}

func TestSettingsDialogTogglesMacOSWorkerNotifications(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
	m := applySettingsInput(testModel(50, 24), discoverMessage{})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	find(t, m, "macOS notifications: On")

	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyCtrlN})
	find(t, m, "macOS notifications: Off")
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})

	m = applySettingsInput(testModel(50, 24), discoverMessage{})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	x, y := find(t, m, "macOS notifications: Off")
	m = click(m, x, y)
	find(t, m, "macOS notifications: On")
}

func TestSettingsDialogTogglesWorkerSounds(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
	m := applySettingsInput(testModel(50, 24), discoverMessage{})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	find(t, m, "Sounds: Off")

	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyCtrlS})
	find(t, m, "Sounds: On")
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})

	m = applySettingsInput(testModel(50, 24), discoverMessage{})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	x, y := find(t, m, "Sounds: On")
	m = click(m, x, y)
	find(t, m, "Sounds: Off")
}

func TestSettingsDialogSetsTheHeavyCommandLimit(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
	m := applySettingsInput(testModel(50, 24), discoverMessage{})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	find(t, m, "Heavy commands at once: 2")

	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyCtrlT})
	find(t, m, "Heavy commands at once: 3")
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})
	settings, err := local.ReadTUISettings()
	if err != nil || settings.HeavyCommandLimit != 3 {
		t.Fatalf("saved settings = %+v, %v", settings, err)
	}

	m = applySettingsInput(testModel(50, 24), discoverMessage{})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	x, y := find(t, m, "Heavy commands at once: 3")
	for range 5 {
		m = click(m, x, y)
	}
	// After 8 comes 1 again.
	find(t, m, "Heavy commands at once: 8")
	m = click(m, x, y)
	find(t, m, "Heavy commands at once: 1")
}

func applySettingsInput(m model, msg tea.Msg) model {
	next, cmd := m.Update(msg)
	if cmd != nil {
		if result := cmd(); result != nil {
			next, _ = next.Update(result)
		}
	}
	return next.(model)
}

func editSettingsThreshold(m model, value string) model {
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyCtrlU})
	return applySettingsInput(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(value)})
}

func TestSettingsDialogRejectsInvalidInput(t *testing.T) {
	file := writeSettingsFixture(t, "{\"context_warning_threshold\":65}", 0o600)
	m := applySettingsInput(testModel(50, 24), discoverMessage{})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})

	for _, value := range []string{"-1", "101", "invalid"} {
		m = editSettingsThreshold(m, value)
		m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})
		find(t, m, "Enter a whole number from 0 to 100.")
	}

	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "{\"context_warning_threshold\":65}" {
		t.Fatalf("invalid input replaced saved settings with %s", data)
	}

	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEsc})
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	find(t, m, "› 65")
}

func TestSettingsThemePreviewsAndPersists(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":65}`, 0o600)
	t.Setenv("BETTER_ORCHESTRATOR_BACKGROUND", "")
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(profile) })

	m := applySettingsInput(testModel(50, 24), discoverMessage{})
	originalHeader, _, _ := strings.Cut(m.View(), "◆")
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	find(t, m, "› 65")
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyDown})
	expectBackground(t, m, "\x1b[48;2;16;24;40m")

	x, y := find(t, m, "Forest")
	m = click(m, x, y)
	find(t, m, "▸ Forest")
	expectBackground(t, m, "\x1b[48;2;20;32;28m")
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEsc})
	if actual := m.View(); !strings.HasPrefix(actual, originalHeader) {
		t.Fatal("escaping the preview did not restore the prior theme")
	}

	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
	find(t, m, "▸ Auto")
	x, y = find(t, m, "Paper")
	m = click(m, x, y)
	m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})
	expectBackground(t, m, "\x1b[48;2;249;247;241m")

	reopened := applySettingsInput(testModel(80, 24), discoverMessage{})
	expectBackground(t, reopened, "\x1b[48;2;249;247;241m")
	reopened = applySettingsInput(reopened, tea.KeyMsg{Type: tea.KeyF9})
	find(t, reopened, "▸ Paper")
	find(t, reopened, "› 65")
}

func TestTwoSettingsDialogsPreserveIndependentChanges(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
	first := applySettingsInput(testModel(50, 24), discoverMessage{})
	second := applySettingsInput(testModel(50, 24), discoverMessage{})
	first = applySettingsInput(first, tea.KeyMsg{Type: tea.KeyF9})
	second = applySettingsInput(second, tea.KeyMsg{Type: tea.KeyF9})

	first = editSettingsThreshold(first, "50")
	applySettingsInput(first, tea.KeyMsg{Type: tea.KeyEnter})

	x, y := find(t, second, "Paper")
	second = click(second, x, y)
	second = applySettingsInput(second, tea.KeyMsg{Type: tea.KeyEnter})
	second = applySettingsInput(second, tea.KeyMsg{Type: tea.KeyF9})
	find(t, second, "› 50")
	find(t, second, "▸ Paper")
}

func TestSettingsSaveQueuesPreferencesBehindAnInFlightLayoutChange(t *testing.T) {
	writeSettingsFixture(t, `{"context_warning_threshold":80}`, 0600)
	m := testModel(120, 30)
	m.loadSettings()

	next, saveLayout := m.Update(tea.KeyMsg{Type: tea.KeyF2})
	if saveLayout == nil {
		t.Fatal("F2 did not schedule a layout save")
	}
	m = shortcut(next.(model), tea.KeyF9)
	m = editSettingsThreshold(m, "65")
	next, concurrent := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if concurrent != nil || !next.(model).settingsDialog.pending {
		t.Fatal("preferences started a concurrent save instead of waiting for F2")
	}

	layoutSaved := saveLayout()
	next, savePreferences := next.Update(layoutSaved)
	if next.(model).workerGrouping() != local.GroupByRun || savePreferences == nil {
		t.Fatal("F2 did not apply its setting and release the queued preferences save")
	}
	next, _ = next.Update(savePreferences())
	next, _ = next.Update(layoutSaved)
	m = next.(model)
	if m.workerGrouping() != local.GroupByRun || m.contextWarningThreshold() != 65 || m.settingsDialog != nil {
		t.Fatalf("saved preferences and layout did not both apply: %+v", m.settings)
	}

	m.loadSettings()
	if m.workerGrouping() != local.GroupByRun || m.contextWarningThreshold() != 65 {
		t.Fatalf("layout and preferences did not both persist: %+v", m.settings)
	}
}

func TestShortSettingsDialogKeepsThemeAndErrorVisible(t *testing.T) {
	for _, rows := range []int{9, 11} {
		m := applySettingsInput(testModel(50, rows), tea.KeyMsg{Type: tea.KeyF9})
		x, y := find(t, m, "Paper")
		m = click(m, x, y)
		find(t, m, "▸ Paper")

		m = editSettingsThreshold(m, "101")
		m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})
		find(t, m, "Enter a whole number from 0 to 100.")
		find(t, m, "▸ Paper")
	}
}

func TestPaperColorsPlainCleanupDetails(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_BACKGROUND", "")
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(profile) })

	m := testModel(80, 24)
	m.settings = &local.TUISettings{Theme: local.ThemePaper}
	m.cleanup = &cleanupReview{workerID: "w1", preview: core.CleanupPreview{Path: "/src/api"}}
	_, y := find(t, m, `Path "/src/api"`)
	line := strings.Split(m.View(), "\n")[y]
	before, _, _ := strings.Cut(line, "Path ")
	color := lipgloss.NewStyle().Foreground(lipgloss.Color("#242F40")).Render("x")
	foreground, _, _ := strings.Cut(color, "x")
	if lastReset := strings.LastIndex(before, "\x1b[0m"); !strings.Contains(before[lastReset+len("\x1b[0m"):], strings.TrimSuffix(strings.TrimPrefix(foreground, "\x1b["), "m")) {
		t.Fatalf("plain cleanup text did not receive Paper foreground: %q", line)
	}
}

func expectBackground(t *testing.T, m model, prefix string) {
	t.Helper()
	header, _, _ := strings.Cut(m.View(), "◆")
	if !strings.Contains(header, strings.TrimSuffix(strings.TrimPrefix(prefix, "\x1b["), "m")) {
		t.Errorf("terminal header lacks background %q: %q", prefix, header)
	}
}

func TestSettingsDialogHandlesUnreadableAndUnsafeSettings(t *testing.T) {
	t.Run("corrupt settings can be repaired", func(t *testing.T) {
		writeSettingsFixture(t, "broken", 0o600)
		m := applySettingsInput(testModel(50, 24), discoverMessage{})
		x, y := find(t, m, "F9 prefs!")
		m = click(m, x, y)
		find(t, m, "Using default settings.")
		find(t, m, "› 80")

		m = editSettingsThreshold(m, "25")
		m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})
		find(t, m, "Workers")
		m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF9})
		find(t, m, "› 25")
	})

	for _, mode := range []os.FileMode{0o400, 0o644} {
		t.Run(strconv.FormatUint(uint64(mode), 8), func(t *testing.T) {
			initial := "{\"context_warning_threshold\":15}"
			file := writeSettingsFixture(t, initial, mode)
			m := applySettingsInput(testModel(50, 24), discoverMessage{})
			x, y := find(t, m, "F9 prefs!")
			m = click(m, x, y)
			find(t, m, "Using default settings.")
			find(t, m, "› 80")

			m = editSettingsThreshold(m, "75")
			m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEnter})
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != initial {
				t.Fatalf("save wrote to the unsafe settings file: %s", data)
			}
			m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyEsc})
			find(t, m, "Workers")
		})
	}
}

func writeSettingsFixture(t *testing.T, contents string, mode os.FileMode) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(root, "settings.json")
	if err := os.WriteFile(file, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
	// Set the exact mode under test even when the process umask is restrictive.
	if err := os.Chmod(file, mode); err != nil {
		t.Fatal(err)
	}

	return file
}
