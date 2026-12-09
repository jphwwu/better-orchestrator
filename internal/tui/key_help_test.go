package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// scrollHelpTo pages through the open key help until the text is on screen
// and returns the model with the position of the text.
func scrollHelpTo(t *testing.T, m model, text string) (model, int, int) {
	t.Helper()
	for range 20 {
		for y, line := range screen(m) {
			if x := strings.Index(line, text); x >= 0 {
				return m, lipgloss.Width(line[:x]), y
			}
		}

		m = shortcut(m, tea.KeyPgDown)
	}

	t.Fatalf("the key help never shows %q", text)
	return m, 0, 0
}

// footerText is every row of the footer, joined by a space.
func footerText(m model) string {
	rows := screen(m)[m.height-m.footerHeight():]
	for index := range rows {
		rows[index] = strings.TrimSpace(rows[index])
	}

	return strings.Join(rows, " ")
}

// footerButtonPosition is where the button of an action sits in the footer: the
// column and the screen row.
func footerButtonPosition(t *testing.T, m model, action string) (int, int) {
	t.Helper()

	for row, placed := range m.footerRows() {
		for _, b := range placed {
			if b.action == action {
				return b.x, m.height - m.footerHeight() + row
			}
		}
	}

	t.Fatalf("the footer has no %q button:\n%s", action, footerText(m))
	return 0, 0
}

// footerKeys counts the keys in the footer, without the "?" button.
func footerKeys(m model) int {
	count := 0
	for _, button := range m.footerPlaced() {
		if button.action != "help" {
			count++
		}
	}

	return count
}

func pendingApproval(m model) model {
	m.data.Workers[0].Status = "awaiting approval"
	request := m.data.Requests["r2"]
	request.Approvals = []core.Approval{{ID: "approval_1", State: "pending", Sequence: 1}}
	m.data.Requests["r2"] = request

	return m
}

func failedWorker(m model) model {
	m.data.Workers[0].Status = "ready"
	m.data.Workers[0].LatestRequestID = "r2"
	request := m.data.Requests["r2"]
	request.Status, request.Error = "failed", "boom"
	m.data.Requests["r2"] = request

	return m
}

func TestFooterShowsAtMostFourStateKeysAndTheHelpKey(t *testing.T) {
	states := map[string]func(model) model{
		"working":  func(m model) model { return m },
		"approval": pendingApproval,
		"failed":   failedWorker,
		"ready":    func(m model) model { m.selectWorker(1); return m },
		"changes": func(m model) model {
			m.data.Workers[0].Worktree = &core.Worktree{Path: "/wt", Branch: "worker/w1"}
			return m
		},
		"no worker": func(m model) model { m.data.Workers = nil; return m },
	}

	for name, prepare := range states {
		for _, width := range []int{50, 80, 150} {
			m := prepare(testModel(width, 24))
			if keys := footerKeys(m); keys > footerKeyLimit {
				t.Errorf("%s at %d columns: the footer shows %d keys:\n%s", name, width, keys, footerText(m))
			}
			footerButtonPosition(t, m, "help")
			if rows := len(m.footerRows()); rows != 2 {
				t.Errorf("%s at %d columns: the footer has %d rows", name, width, rows)
			}
		}
	}
}

func TestFooterChoosesKeysByTheSelectedWorkersState(t *testing.T) {
	changes := func(m model) model {
		m.data.Workers[0].Worktree = &core.Worktree{Path: "/wt", Branch: "worker/w1"}
		return m
	}

	for _, tc := range []struct {
		name    string
		model   model
		want    []string
		missing []string
	}{
		{"working", changes(testModel(120, 24)), []string{"Ctrl+K cancel worker", "F3 attention", "F10 changes"}, []string{"F4 review", "retry"}},
		{"approval", pendingApproval(testModel(120, 24)), []string{"F4 review", "Ctrl+K cancel worker", "F3 attention"}, []string{"retry"}},
		{"failed", failedWorker(testModel(120, 24)), []string{"Ctrl+R retry", "F8 restart"}, []string{"cancel worker", "F4 review"}},
	} {
		text := footerText(tc.model)
		for _, want := range tc.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the footer lacks %q:\n%s", tc.name, want, text)
			}
		}
		for _, missing := range tc.missing {
			if strings.Contains(text, missing) {
				t.Errorf("%s: the footer shows %q:\n%s", tc.name, missing, text)
			}
		}
	}
}

func TestCancelStaysInTheFooterWhileTheSelectedWorkerHasWork(t *testing.T) {
	for _, width := range []int{50, 80, 150} {
		for name, m := range map[string]model{
			"working":  testModel(width, 24),
			"approval": pendingApproval(testModel(width, 24)),
			"review": func() model {
				next, _ := pendingApproval(testModel(width, 24)).trigger("review")
				return next.(model)
			}(),
		} {
			if _, ok := cancelPlaced(m.footerPlaced()); !ok {
				t.Errorf("%s at %d columns: the footer lacks the cancel key:\n%s", name, width, footerText(m))
			}
		}
	}
}

func TestFooterListsAttentionInTheFirstRowOnlyWhenItIsAMainKeyOfTheSecond(t *testing.T) {
	m := testModel(120, 24)
	if !strings.Contains(footerText(m), "F3 attention") {
		t.Fatalf("an unread reply needs the user, but the footer lacks F3:\n%s", footerText(m))
	}
	if slices.ContainsFunc(m.footerPlaced(), func(b placed) bool { return b.action == "attention" }) {
		t.Fatalf("the first row repeats the key of the second row:\n%s", footerText(m))
	}

	for id, request := range m.data.Requests {
		request.ResultRead = true
		m.data.Requests[id] = request
	}
	m.sessions = m.sessions[:1]
	if !strings.Contains(footerText(m), "F3") {
		t.Fatalf("the second row always shows F3:\n%s", footerText(m))
	}
}

func TestQuestionMarkOpensTheHelpOnlyWhenTheMessageIsEmpty(t *testing.T) {
	if opened := typeText(testModel(120, 30), "?"); opened.help == nil {
		t.Fatal("? did not open the help with an empty message")
	}

	// The drafts map is shared between copies of a model, so each case starts
	// from a model of its own.
	typing := typeText(testModel(120, 30), "why")
	typing = typeText(typing, "?")
	if typing.help != nil || string(typing.drafts["w1"].text) != "why?" {
		t.Fatalf("? inside a message opened the help or was lost: help=%v draft=%q", typing.help != nil, string(typing.drafts["w1"].text))
	}

	pasted, _ := testModel(120, 30).Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?"), Paste: true})
	if pasted.(model).help != nil || string(pasted.(model).drafts["w1"].text) != "?" {
		t.Fatal("a pasted ? opened the help or was lost")
	}
}

func TestQuestionMarkStaysTextInsideDialogs(t *testing.T) {
	m := shortcut(testModel(120, 30), tea.KeyF7)
	m = typeText(m, "?")
	if m.help != nil || !strings.Contains(string(m.rename.draft.text), "?") {
		t.Fatalf("? in the rename dialog opened the help or was lost: %q", string(m.rename.draft.text))
	}
}

func TestHelpOpensByButtonAndClosesWithEsc(t *testing.T) {
	m := testModel(120, 30)
	x, y := find(t, m, "? all keys")
	m = click(m, x, y)
	if m.help == nil {
		t.Fatal("the button did not open the help")
	}
	find(t, m, "All keys")
	find(t, m, "Esc back")

	m = shortcut(m, tea.KeyEsc)
	if m.help != nil {
		t.Fatal("Esc did not close the help")
	}
	find(t, m, "api · writing")
}

func TestHelpListsEveryKeyTheMainScreenAccepts(t *testing.T) {
	listed := map[string]bool{}
	for _, group := range helpGroups() {
		for _, entry := range group.entries {
			for _, key := range entry.keys {
				listed[key] = true
			}
		}
	}

	for key := range mainKeyActions {
		if !listed[key] {
			t.Errorf("the help does not list %q", key)
		}
	}
	for keyType := range earlyKeyActions {
		if key := (tea.KeyMsg{Type: keyType}).String(); !listed[key] {
			t.Errorf("the help does not list %q", key)
		}
	}

	// Keys that only dialogs read, and the keys handled apart from the maps.
	for _, key := range []string{"?", "enter", "a", "d", "w", "r", "p", "esc", "space", "ctrl+x", "ctrl+u", "ctrl+d", "pgup", "pgdown"} {
		if !listed[key] {
			t.Errorf("the help does not list %q", key)
		}
	}
}

func TestHelpEntriesRunTheActionOfTheirKey(t *testing.T) {
	for _, group := range helpGroups() {
		for _, entry := range group.entries {
			// Entries without an action are keys that only a dialog reads.
			if entry.action == "" {
				continue
			}

			want := keyActionNames[entry.keys[0]]
			if entry.keys[0] == "enter" {
				want = "send"
			}
			if entry.keys[0] == "left" {
				want = "section-toggle"
			}
			if entry.keys[0] == "?" {
				want = "help"
			}
			if entry.action != want {
				t.Errorf("%v: action %q, want %q", entry.keys, entry.action, want)
			}
		}
	}
}

func TestHelpShowsKeysInTheNotationOfTheSystem(t *testing.T) {
	for goos, want := range map[string][]string{
		"darwin": {"⌃K", "⌃U/⌃D", "F3", "↑/↓"},
		"linux":  {"Ctrl+K", "Ctrl+U/D", "F3", "↑/↓"},
	} {
		m := platformModel(120, 80, goos)
		m.openHelp()
		text := strings.Join(screen(m), "\n")
		for _, key := range want {
			if !strings.Contains(text, key) {
				t.Errorf("%s: the help lacks %q:\n%s", goos, key, text)
			}
		}
	}
}

func TestHelpEntryIsAButton(t *testing.T) {
	m := testModel(120, 40)
	m.openHelp()
	x, y := find(t, m, "Cancel the worker's work")
	next := click(m, x, y)
	if _, pending := next.cancellations["w1"]; !pending || next.help != nil {
		t.Fatalf("click on the entry did not close the help and cancel (help open: %v)", next.help != nil)
	}
}

func TestHelpScrollsAndFitsEveryWidth(t *testing.T) {
	for _, size := range [][2]int{{150, 40}, {80, 24}, {50, 12}, {30, 8}} {
		m := testModel(size[0], size[1])
		m.openHelp()

		lines := strings.Split(m.View(), "\n")
		if len(lines) != size[1] {
			t.Errorf("%dx%d: %d rows", size[0], size[1], len(lines))
		}
		for _, line := range lines {
			if width := lipgloss.Width(line); width > size[0] {
				t.Errorf("%dx%d: a row is %d cells wide: %q", size[0], size[1], width, ansi.Strip(line))
			}
		}
	}

	m := testModel(80, 12)
	m.openHelp()
	first := strings.Join(screen(m), "\n")
	m = shortcut(m, tea.KeyPgDown)
	if second := strings.Join(screen(m), "\n"); second == first {
		t.Fatal("PgDn did not scroll the help")
	}
	if m.help.offset == 0 {
		t.Fatal("the offset did not move")
	}

	m, _, _ = scrollHelpTo(t, m, "Clear a text field")
}

func TestHelpKeepsQuitAndEscAsFooterButtons(t *testing.T) {
	m := testModel(80, 24)
	m.openHelp()
	text := footerText(m)
	for _, want := range []string{"Esc back", "Ctrl+U/D scroll", "Ctrl+C quit"} {
		if !strings.Contains(text, want) {
			t.Errorf("the help footer lacks %q:\n%s", want, text)
		}
	}

	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC}); cmd == nil {
		t.Fatal("Ctrl+C in the help did not quit")
	}
}

func TestEveryKeyKeepsItsFunctionWithoutAFooterButton(t *testing.T) {
	// Rename, preferences and the model picker left the footer; their keys work.
	m := testModel(80, 24)
	for key, check := range map[tea.KeyType]func(model) bool{
		tea.KeyF7:  func(m model) bool { return m.rename != nil },
		tea.KeyF8:  func(m model) bool { return m.modelPicker != nil },
		tea.KeyF9:  func(m model) bool { return m.settingsDialog != nil },
		tea.KeyF1:  func(m model) bool { return m.closeConfirmation != nil },
		tea.KeyF6:  func(m model) bool { return m.cleanup != nil },
		tea.KeyF11: func(m model) bool { return m.archive != nil },
	} {
		if !check(shortcut(m, key)) {
			t.Errorf("%v no longer does its work", key)
		}
	}
}

func TestSettingsProblemStaysVisibleInTheFooter(t *testing.T) {
	m := testModel(120, 24)
	m.settingsError = errTest("broken")
	if !strings.Contains(footerText(m), "F9 prefs!") {
		t.Fatalf("a settings problem is hidden:\n%s", footerText(m))
	}

}

func TestFooterAttentionButtonJumpsToTheNextItem(t *testing.T) {
	m := testModel(120, 24)
	x, y := find(t, m, "F3 attention")
	next := click(m, x, y)
	if len(next.attentionVisited) == 0 {
		t.Fatal("clicking the attention button did not visit an item")
	}
}
