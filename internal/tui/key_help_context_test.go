package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// helpEntryTexts is what each entry of the open key help says, its wrapped
// lines joined, keyed by group title and keys.
func helpEntryTexts(m model) map[string]string {
	texts := map[string]string{}
	group := ""
	key := ""
	for _, line := range m.helpLines(m.reviewWidth()) {
		plain := ansi.Strip(line.text)
		switch {
		case plain == "":
			key = ""
		case !strings.HasPrefix(plain, " "):
			group, key = plain, ""
		case !strings.HasPrefix(plain, "   "):
			fields := strings.Fields(plain)
			key = group + "/" + fields[0]
			texts[key] = strings.Join(fields[1:], " ")
		case key != "":
			texts[key] += " " + strings.Join(strings.Fields(plain), " ")
		}
	}

	return texts
}

// wantHelp checks one entry of the open key help for the fragments it says.
func wantHelp(t *testing.T, m model, entry string, fragments ...string) {
	t.Helper()
	text, ok := helpEntryTexts(m)[entry]
	if !ok {
		t.Errorf("the help has no entry %q:\n%s", entry, strings.Join(m.helpBody(), "\n"))
		return
	}
	for _, fragment := range fragments {
		if !strings.Contains(text, fragment) {
			t.Errorf("help entry %q = %q, want %q", entry, text, fragment)
		}
	}
}

// pagedHelpRows returns the rendered rows reached with Page Down.
func pagedHelpRows(m model) []string {
	var rows []string
	for {
		rows = append(rows, screen(m)...)
		before := m.help.offset
		if m = shortcut(m, tea.KeyPgDown); m.help.offset == before {
			return rows
		}
	}
}

// readableHelp reads the paged help without its frame or line breaks.
func readableHelp(m model) string {
	var rows []string
	for _, line := range pagedHelpRows(m) {
		if inner, found := strings.CutPrefix(line, "│"); found {
			rows = append(rows, strings.TrimSpace(strings.TrimSuffix(inner, "│")))
		}
	}
	return strings.Join(strings.Fields(strings.Join(rows, " ")), " ")
}

// sendKeys names the entries of the three send paths as the system writes
// them.
func sendKeys(m model) (enter, now, interrupt string) {
	return "Conversation/Enter", "Conversation/" + m.keys.showAll([]string{"ctrl+s", "alt+n"}),
		"Conversation/" + m.keys.showAll([]string{"ctrl+b", "alt+i"})
}

// Acceptance: at 80x24 the effect of a restart with F8 and the difference
// between Enter, Ctrl+S and Ctrl+B are understandable without a wider window,
// and at 50 columns the whole explanation stays reachable. macOS and Linux
// labels at 50, 80 and 150 columns, with and without a draft; the visible
// statement is checked, not only that the lines fit.
func TestKeyHelpStatesTheConsequencesAtEveryWidth(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		for _, width := range []int{50, 80, 150} {
			for _, draft := range []string{"", "also check the tests?"} {
				t.Run(fmt.Sprintf("%s/%d/draft=%v", goos, width, draft != ""), func(t *testing.T) {
					m := platformModel(width, 24, goos)
					if draft != "" {
						m = typeText(m, draft)
					}
					m.openHelp()

					shown := readableHelp(m)
					for _, want := range []string{
						"Change the model, or restart a working one: that cancels it, after asking.",
						"Queues behind the running request",
						"Keeps the running request and adds your message (send now)",
						"Stops the running request, then starts your message (interrupt and send)",
						"Review the pending approval or question of the selected worker",
						m.keys.showAll([]string{"ctrl+b", "alt+i"}), m.keys.showAll([]string{"ctrl+s", "alt+n"}),
					} {
						if !strings.Contains(shown, want) {
							t.Errorf("the help never shows %q:\n%s", want, shown)
						}
					}

					for index, line := range screen(m) {
						if got := lipgloss.Width(line); got > width {
							t.Errorf("row %d is %d cells wide: %q", index, got, line)
						}
					}
				})
			}
		}
	}
}

// Acceptance: at 80x24 the three send paths are on one page, so they can be
// compared (one PgDn from the top).
func TestKeyHelpShowsTheSendPathsTogetherAt80x24(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		m := platformModel(80, 24, goos)
		m.openHelp()
		m = shortcut(m, tea.KeyPgDown)
		page := strings.Join(screen(m), "\n")
		for _, want := range []string{"Queues behind", "adds your message", "(send now)", "(interrupt and", "Stops the running request"} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the second page lacks %q:\n%s", goos, want, page)
			}
		}
	}
}

// Acceptance: the help considers available and locked send paths.
func TestKeyHelpSaysWhichSendPathsAreAvailableNow(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		prepare               func(model) model
		enter, now, interrupt string
	}{
		{"working", func(m model) model { return m },
			"Now: queues", "Now: available", "Now: available"},
		{"awaiting approval", pendingApproval,
			"Now: queues", "Now: available", "Now: available"},
		{"idle", func(m model) model { m.selectWorker(1); return m },
			"Now: sends at once", "Now: sends like Enter", "Now: sends like Enter"},
		{"runtime without send now and interrupt", func(m model) model {
			m.data.Workers[0].SendNowUnavailable = "no steering"
			m.data.Workers[0].InterruptUnavailable = "a stop ends the session"
			return m
		}, "Now: queues", "Now: locked: no steering", "Now: locked: a stop ends the session"},
		{"unknown status", func(m model) model { m.data.Workers[0].Status = "dreaming"; return m },
			"Now: queues, status unknown", "Now: locked, status unknown", "Now: locked, status unknown"},
		{"cancellation pending", func(m model) model { m.cancellations["w1"] = cancellation{}; return m },
			"Now: sends after the cancel", "Now: locked while canceling", "Now: locked while canceling"},
		{"message in flight", func(m model) model { m.drafts["w1"] = draft{pending: true}; return m },
			"Now: locked, still sending", "Now: locked, still sending", "Now: locked, still sending"},
		{"worker closing", func(m model) model { m.closingWorkers = map[string]bool{"w1": true}; return m },
			"Now: locked, worker closing", "Now: locked, worker closing", "Now: locked, worker closing"},
		{"expired decision", func(m model) model { m.decisionExpired = "gone"; return m },
			"Now: locked, Esc the notice", "Now: locked, Esc the notice", "Now: locked, Esc the notice"},
		{"no worker", func(m model) model { m.data.Workers = nil; return m },
			"Now: no worker selected", "Now: no worker selected", "Now: no worker selected"},
		{"dialog below", func(m model) model {
			next, _ := pendingApproval(m).trigger("review")
			return next.(model)
		},
			"Now: locked, close this view", "Now: locked, close this view", "Now: locked, close this view"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.prepare(testModel(80, 40))
			m.openHelp()
			enter, now, interrupt := sendKeys(m)
			wantHelp(t, m, enter, tc.enter)
			wantHelp(t, m, now, tc.now)
			wantHelp(t, m, interrupt, tc.interrupt)
		})
	}
}

// A click must not land on another action because a worker became idle
// between two frames: the common states take the same rows.
func TestKeyHelpRowsStayPutWhenTheWorkerFinishes(t *testing.T) {
	for _, width := range []int{50, 80, 150} {
		busy := testModel(width, 24)
		busy.openHelp()
		idle := testModel(width, 24)
		idle.data.Workers[0].Status = "ready"
		idle.openHelp()

		actions := func(m model) []string {
			var actions []string
			for _, line := range m.helpLines(m.reviewWidth()) {
				actions = append(actions, line.action)
			}
			return actions
		}
		if a, b := actions(busy), actions(idle); !slices.Equal(a, b) {
			t.Errorf("%d columns: the rows move when the worker finishes:\n%v\n%v", width, a, b)
		}
	}
}

// Acceptance: from the Inbox it is recognizable which actions need another
// view, and F4 for the first card differs from the selected worker.
func TestKeyHelpFromTheInboxNamesWhatNeedsAnotherView(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		for _, width := range []int{50, 80, 150} {
			for _, draft := range []string{"", "half a message"} {
				t.Run(fmt.Sprintf("%s/%d/draft=%v", goos, width, draft != ""), func(t *testing.T) {
					m := platformModel(width, 24, goos)
					m.inboxOpen = true
					if draft != "" {
						m = typeText(m, draft)
					}
					m.openHelp()

					if first := screen(m); !strings.Contains(strings.Join(first[:6], "\n"), "Inbox") {
						t.Errorf("the help from the Inbox does not start with the Inbox keys:\n%s", strings.Join(first, "\n"))
					}
					mainOnly := "Needs the main screen (" + m.keys.ctrl("L") + "):"
					wantHelp(t, m, "Workers/F6", mainOnly, "Clean up the worktree")
					wantHelp(t, m, "Workers/"+m.keys.show("alt+d"), mainOnly)
					wantHelp(t, m, "Conversation/"+m.keys.ctrl("E"), mainOnly, "Details of the worker")
					wantHelp(t, m, "Conversation/"+m.keys.ctrl("U"), mainOnly, "Delete all text before the cursor")
					wantHelp(t, m, "Workers/F4", "first card", "not necessarily the selected worker")
					wantHelp(t, m, "Inbox/F4", "first card", "whichever worker is selected")
					wantHelp(t, m, "Workers/F1", "workers only")

					for _, entry := range []string{"Workers/F3", "Workers/F8", "Conversation/Enter", "Conversation/" + m.keys.ctrl("T")} {
						if text := helpEntryTexts(m)[entry]; strings.Contains(text, "Needs the main screen") {
							t.Errorf("%q works in the Inbox but the help says %q", entry, text)
						}
					}
				})
			}
		}
	}

	main := testModel(80, 40)
	main.openHelp()
	if shown := readableHelp(main); strings.Contains(shown, "Needs the main screen") || strings.Contains(shown, "not necessarily") {
		t.Errorf("the help of the main screen carries Inbox notes:\n%s", shown)
	}
}

// Every entry the Inbox help offers as a button has a keyboard action in the
// Inbox, so a click never does what the key cannot.
func TestInboxHelpButtonsMatchTheInboxKeyboard(t *testing.T) {
	m := testModel(120, 200)
	m.inboxOpen = true

	for _, group := range m.helpGroupsShown() {
		for _, entry := range group.entries {
			if entry.action == "" || entry.action == "send" || entry.action == "help" || entry.action == "mouse" {
				continue
			}
			key := entry.keys[0]
			_, inInbox := inboxKeyActions[key]
			early := false
			for keyType := range earlyKeyActions {
				early = early || (tea.KeyMsg{Type: keyType}).String() == key
			}
			if !inInbox && !early && key != "left" {
				t.Errorf("%v %q is a button in the Inbox, but the key does nothing there", entry.keys, entry.label)
			}
		}
	}
}

// Ctrl+S and Ctrl+B do nothing in the worktree changes, so a click on their
// entries over that view must not send or interrupt either.
func TestKeyHelpSendEntriesRunNothingOverAViewThatTakesTheKeys(t *testing.T) {
	for _, label := range []string{"Queues behind", "adds your message", "Stops the running request"} {
		m := testModel(120, 40)
		m = typeText(m, "stop")
		m.changes = &worktreeReview{workerID: "w1"}
		if _, cmd := keyOf(m, ctrlInterruptKey); cmd != nil {
			t.Fatal("Ctrl+B sends from the worktree changes; the help has to offer it then")
		}
		m.openHelp()
		help, x, y := scrollHelpTo(t, m, label)
		next, cmd := keyClick(help, x, y)
		if cmd != nil || next.drafts["w1"].pending || next.help == nil {
			t.Errorf("a click on %q acted over the worktree changes", label)
		}
	}
}

// keyClick is a left click that also returns its command.
func keyClick(m model, x, y int) (model, tea.Cmd) {
	next, cmd := m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	return next.(model), cmd
}

// Ctrl+E in the Inbox does not leave it, so a click on its help entry must
// not either; on the main screen key and click both open the details.
func TestKeyHelpDetailsEntryFollowsTheKeyboard(t *testing.T) {
	inbox := testModel(120, 40)
	inbox.inboxOpen = true
	inbox = typeText(inbox, "draft")
	if pressed := shortcut(inbox, tea.KeyCtrlE); pressed.detail != nil {
		t.Fatal("Ctrl+E opened the details from the Inbox; the help has to say so")
	}
	inbox.openHelp()
	help, x, y := scrollHelpTo(t, inbox, "Details of the worker")
	next := click(help, x, y)
	if next.help == nil || next.detail != nil {
		t.Fatal("a click on a main screen entry left the Inbox or the help")
	}

	main := testModel(120, 40)
	main.openHelp()
	help, x, y = scrollHelpTo(t, main, "Details of the worker")
	if next := click(help, x, y); next.help != nil || next.detail == nil {
		t.Fatal("a click did not open the details from the main screen")
	}
}

// Acceptance: click areas and text stay together while scrolling and
// resizing.
func TestKeyHelpClicksFollowTheTextAfterScrollingAndResizing(t *testing.T) {
	m := testModel(50, 24)
	m.openHelp()
	for range 30 {
		m = shortcut(m, tea.KeyPgDown)
	}
	end := m.help.offset

	// A wider window has fewer lines than the offset counts.
	next, _ := m.Update(tea.WindowSizeMsg{Width: 150, Height: 24})
	m = next.(model)
	shown := strings.Join(screen(m), "\n")
	if m = shortcut(m, tea.KeyUp); strings.Join(screen(m), "\n") == shown {
		t.Fatalf("after resizing, one line up did not move (offset %d, was %d)", m.help.offset, end)
	}

	for range 30 {
		m = shortcut(m, tea.KeyPgUp)
	}
	m, x, y := scrollHelpTo(t, m, "Rename the worker")
	if click(m, x, y).rename == nil {
		t.Fatal("the click did not run the entry it shows")
	}

	// The rows outside the box run nothing.
	for _, row := range []int{m.geometry().body.y, m.geometry().body.y + m.geometry().body.h - 1} {
		if after := click(m, 5, row); after.help == nil {
			t.Fatalf("a click on the frame row %d ran an entry", row)
		}
	}
}

// Acceptance: Esc keeps the selection and the draft, typed and pasted
// question marks stay message text, and the restart confirmation stays.
func TestKeyHelpKeepsSelectionDraftAndRestartConfirmation(t *testing.T) {
	for _, inbox := range []bool{false, true} {
		m := testModel(120, 30)
		m.inboxOpen = inbox
		m.selectWorker(1)
		m = typeText(m, "why")
		m = typeText(m, "?")
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(" ?"), Paste: true})
		m = next.(model)
		if m.help != nil || string(m.drafts["w2"].text) != "why? ?" {
			t.Fatalf("inbox=%v: draft = %q, help open %v", inbox, string(m.drafts["w2"].text), m.help != nil)
		}

		m = deliver(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}, Alt: true})
		if m.help == nil {
			t.Fatalf("inbox=%v: Alt+H did not open the help", inbox)
		}
		m = shortcut(shortcut(m, tea.KeyPgDown), tea.KeyEsc)
		if m.help != nil || m.selected != 1 || m.inboxOpen != inbox || string(m.drafts["w2"].text) != "why? ?" {
			t.Fatalf("inbox=%v: after Esc selected %d, draft %q", inbox, m.selected, string(m.drafts["w2"].text))
		}
	}

	m := workingWorkerModel("codex", false)
	m.openHelp()
	help, x, y := scrollHelpTo(t, m, "Change the model")
	m = click(help, x, y)
	if m.modelPicker == nil || m.modelPicker.confirm || m.modelPicker.saving {
		t.Fatalf("the click did not only open the picker: %+v", m.modelPicker)
	}
	m.modelPicker.load(codexCatalog(), nil)
	m, cmd := pressKey(m, tea.KeyMsg{Type: tea.KeyCtrlR})
	if cmd != nil || !m.modelPicker.confirm {
		t.Fatalf("restart started without its confirmation: %+v", m.modelPicker)
	}
}

// The built-in demo sends nothing, so the help of the actual demo model must
// not call a send path available, and a click on one must not try to deliver.
func TestDemoKeyHelpLocksEverySendPath(t *testing.T) {
	for _, width := range []int{50, 80, 150} {
		for _, tab := range []struct {
			session string
			worker  int
		}{{"demo", 0}, {"demo", 1}, {"demo", 2}, {"demo-approval", 0}} {
			for _, draft := range []string{"", "Continue"} {
				t.Run(fmt.Sprintf("%d/%s/%d/draft=%v", width, tab.session, tab.worker, draft != ""), func(t *testing.T) {
					m := stepDemo(t, newDemoModel(t.Context()), tea.WindowSizeMsg{Width: width, Height: 24})
					m.switchSession(tab.session)
					m.selectWorker(tab.worker)
					if draft != "" {
						m = typeText(m, draft)
					}
					m.openHelp()

					enter, now, interrupt := sendKeys(m)
					wantHelp(t, m, enter, "Queues behind the running request", "Now: locked, demo mode")
					wantHelp(t, m, now, "adds your message (send now)", "Now: locked, demo mode")
					wantHelp(t, m, interrupt, "(interrupt and send)", "Now: locked, demo mode")
					wantHelp(t, m, "Conversation/"+m.keys.ctrl("T"), "Rendered or raw text", "full errors")
					for _, line := range m.helpLines(m.reviewWidth()) {
						switch line.action {
						case "send", "send-now", "interrupt-send":
							t.Errorf("a click on %q runs %q", ansi.Strip(line.text), line.action)
						}
					}
					for index, line := range screen(m) {
						if got := lipgloss.Width(line); got > width {
							t.Errorf("row %d is %d cells wide: %q", index, got, line)
						}
					}
				})
			}
		}
	}
}

// A real click on the entries of the demo help keeps the help and the draft and
// starts nothing.
func TestDemoKeyHelpSendEntriesIgnoreClicks(t *testing.T) {
	for _, label := range []string{"Queues behind", "adds your message", "Stops the running request", "locked, demo mode"} {
		m := stepDemo(t, newDemoModel(t.Context()), tea.WindowSizeMsg{Width: 150, Height: 40})
		m = typeText(m, "Continue")
		m.openHelp()

		help, x, y := scrollHelpTo(t, m, label)
		next, cmd := keyClick(help, x, y)
		if cmd != nil || next.help == nil || next.attentionNotice != "" || string(next.drafts["worker_demo_docs"].text) != "Continue" {
			t.Errorf("a click on %q tried to deliver: notice %q, help open %v", label, next.attentionNotice, next.help != nil)
		}
	}
}
