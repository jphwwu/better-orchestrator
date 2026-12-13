package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// asksToCancel reports whether the cancel confirmation for the worker is open
// and nothing has been canceled yet.
func asksToCancel(m model, workerID string) bool {
	dialog := m.closeConfirmation
	_, canceled := m.cancellations[workerID]

	return dialog != nil && dialog.cancel && dialog.workerID == workerID && !canceled
}

func keyOf(m model, msg tea.KeyMsg) (model, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(model), cmd
}

func TestCtrlKAsksBeforeCancelingAndNamesTheRequests(t *testing.T) {
	m := testModel(120, 30)
	m.data.Workers[0].Name = "Reviewer"
	request := m.data.Requests["r1"]
	request.Status = "working"
	m.data.Requests["r1"] = request

	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})
	if cmd != nil || !asksToCancel(m, "w1") {
		t.Fatal("Ctrl+K did not open the confirmation without canceling")
	}

	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"Reviewer", "2 requests: 1 active, 1 queued", "Enter", "keep working"} {
		if !strings.Contains(text, want) {
			t.Errorf("the confirmation lacks %q:\n%s", want, text)
		}
	}

	m, cmd = keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if _, pending := m.cancellations["w1"]; !pending || cmd == nil || m.closeConfirmation != nil {
		t.Fatal("Enter did not cancel the worker's work")
	}
}

func TestCancelConfirmationSaysThatAStartingWorkerGoesAway(t *testing.T) {
	for _, starting := range []bool{true, false} {
		m := testModel(120, 30)
		m.data.Workers[0].StartupPending = starting
		m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})
		if !asksToCancel(m, "w1") {
			t.Fatal("Ctrl+K did not open the confirmation")
		}

		text := strings.Join(strings.Fields(strings.Join(m.cancelConfirmationLines(200), " ")), " ")

		if goes, stays := strings.Contains(text, "goes away with its request"), strings.Contains(text, "The worker stays"); goes != starting || stays == starting {
			t.Errorf("starting = %t, confirmation = %q", starting, text)
		}
	}
}

func TestCancelConfirmationKeepsTheWorkOnEveryOtherKey(t *testing.T) {
	for name, key := range map[string]tea.KeyMsg{
		"esc":    {Type: tea.KeyEsc},
		"ctrl+c": {Type: tea.KeyCtrlC},
		"ctrl+k": {Type: tea.KeyCtrlK},
		"letter": {Type: tea.KeyRunes, Runes: []rune("y")},
		"space":  {Type: tea.KeySpace, Runes: []rune{' '}},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := keyOf(testModel(120, 30), tea.KeyMsg{Type: tea.KeyCtrlK})
			if !asksToCancel(m, "w1") {
				t.Fatal("the confirmation did not open")
			}

			m, cmd := keyOf(m, key)
			if m.closeConfirmation != nil || len(m.cancellations) != 0 {
				t.Fatalf("%s did not keep the work running", name)
			}
			if cmd != nil {
				t.Fatalf("%s returned a command, such as quit", name)
			}
		})
	}
}

func TestCancelConfirmationButtonsAnswerIt(t *testing.T) {
	m, _ := keyOf(testModel(120, 30), tea.KeyMsg{Type: tea.KeyCtrlK})
	x, y := find(t, m, "keep working")
	if kept := click(m, x, y); kept.closeConfirmation != nil || len(kept.cancellations) != 0 {
		t.Fatal("clicking keep working did not dismiss the confirmation")
	}

	x, y = find(t, m, "cancel worker")
	next, cmd := m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if _, pending := next.(model).cancellations["w1"]; !pending || cmd == nil {
		t.Fatal("clicking cancel worker did not cancel")
	}
}

func TestCancelConfirmationClosesWhenTheWorkerFinishes(t *testing.T) {
	m, _ := keyOf(testModel(120, 30), tea.KeyMsg{Type: tea.KeyCtrlK})
	if !asksToCancel(m, "w1") {
		t.Fatal("the confirmation did not open")
	}

	finished := m.data
	finished.Workers = append(finished.Workers[:0:0], finished.Workers...)
	finished.Workers[0].Status = "ready"
	finished.Requests = make(map[string]core.Request, len(m.data.Requests))
	for id, request := range m.data.Requests {
		if request.Status == "queued" {
			request.Status = "completed"
		}
		finished.Requests[id] = request
	}
	m.applySnapshot(finished)
	if m.closeConfirmation != nil || len(m.cancellations) != 0 {
		t.Fatal("the confirmation stayed open for a worker without work")
	}

	// The work can also end between the snapshot and the answer.
	again, _ := keyOf(testModel(120, 30), tea.KeyMsg{Type: tea.KeyCtrlK})
	again.data = finished
	again, cmd := keyOf(again, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || len(again.cancellations) != 0 || again.closeConfirmation != nil {
		t.Fatal("Enter canceled a worker that had no work left")
	}
}

func TestCancelConfirmationLeavesTheDraftAlone(t *testing.T) {
	m := typeText(testModel(120, 30), "half a message")
	before := string(m.drafts["w1"].text)
	if before != "half a message" {
		t.Fatalf("test needs a draft, got %q", before)
	}

	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})
	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if got := string(m.drafts["w1"].text); got != before {
		t.Fatalf("draft after Ctrl+K and a key in the dialog = %q, want %q", got, before)
	}

	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})
	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if got := string(m.drafts["w1"].text); got != before {
		t.Fatalf("draft after confirming = %q, want %q", got, before)
	}
}

func TestInboxAsksBeforeCancelingToo(t *testing.T) {
	m := testModel(120, 30)
	m.inboxOpen = true

	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})
	if cmd != nil || !asksToCancel(m, "w1") {
		t.Fatal("Ctrl+K in the Inbox did not open the confirmation")
	}

	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.closeConfirmation != nil || len(m.cancellations) != 0 || !m.inboxOpen {
		t.Fatal("Esc did not keep the work running and the Inbox open")
	}

	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})
	m, cmd = keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if _, pending := m.cancellations["w1"]; !pending || cmd == nil {
		t.Fatal("Enter in the Inbox did not cancel")
	}
}
