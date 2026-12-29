package tui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCancelAsksForAPendingSubmittedDraftAndStaysOpenWhileItSends(t *testing.T) {
	m := testModel(120, 30)
	m.selectWorker(1)
	m.drafts["w2"] = draft{pending: true}

	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})
	if !asksToCancel(m, "w2") {
		t.Fatal("Ctrl+K did not ask for a worker whose message is being sent")
	}

	m.applySnapshot(m.data)
	if m.closeConfirmation == nil {
		t.Fatal("the dialog closed while the send was pending")
	}
}

func TestEnterRightAfterTheDialogClosedItselfDoesNotSendTheDraft(t *testing.T) {
	now := time.Now()
	m := testModel(120, 30)
	m.client, _ = recordingClient(t)
	m.clock = func() time.Time { return now }
	m = typeText(m, "hello")
	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})

	finished := m.data
	finished.Workers = append(finished.Workers[:0:0], finished.Workers...)
	finished.Workers[0].Status = "ready"
	finished.Requests = map[string]core.Request{}
	for id, request := range m.data.Requests {
		if request.Status == "queued" {
			request.Status = "completed"
		}
		finished.Requests[id] = request
	}
	m.applySnapshot(finished)
	if m.closeConfirmation != nil {
		t.Fatal("the dialog did not close")
	}

	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || m.drafts["w1"].pending {
		t.Fatal("Enter right after the automatic close sent the draft")
	}

	now = now.Add(time.Second)
	m, cmd = keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || m.drafts["w1"].pending || m.attentionNotice == "" {
		t.Fatal("the queue became an immediate follow-up without warning")
	}
	m, cmd = keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !m.drafts["w1"].pending {
		t.Fatal("Enter after checking the new target no longer sends the draft")
	}
}

func TestCancelConfirmationCancelsTheWorkerItNamedAfterAReorder(t *testing.T) {
	m := testModel(120, 30)
	m, _ = keyOf(m, tea.KeyMsg{Type: tea.KeyCtrlK})

	reordered := m.data
	reordered.Workers = []core.Worker{m.data.Workers[1], m.data.Workers[0]}
	m.applySnapshot(reordered)
	m.selected = 0
	if m.data.Workers[0].ID != "w2" {
		t.Fatal("test needs w2 selected")
	}

	m, cmd := keyOf(m, tea.KeyMsg{Type: tea.KeyEnter})
	if _, pending := m.cancellations["w1"]; !pending || len(m.cancellations) != 1 || cmd == nil {
		t.Fatalf("Enter did not cancel the named worker w1: %v", m.cancellations)
	}
}
