package tui

import (
	"slices"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// typeTimed types text one key every interval, as a person types a message.
func typeTimed(m model, clock *testClock, text string, every time.Duration) model {
	for _, r := range text {
		clock.advance(every)
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
		if r == ' ' {
			msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
		}
		m, _ = run(m, msg)
	}

	return m
}

// deliver hands the model a message without running the command it returns,
// so a snapshot's refresh tick does not hold the test up.
func deliver(m model, msg tea.Msg) model {
	next, _ := m.Update(msg)
	return next.(model)
}

// withRequests is the snapshot of m with its requests copied, ready to change.
func withRequests(m model) core.Snapshot {
	data := m.data
	data.Requests = maps(data.Requests)
	data.Workers = slices.Clone(data.Workers)
	return data
}

func snapshot(m model, data core.Snapshot) snapshotMessage {
	return snapshotMessage{sessionID: m.current, client: m.client, data: data}
}

// noDecision fails the test when anything was sent.
func noDecision(t *testing.T, m model, service *serviceRecorder, what string) {
	t.Helper()
	if got := service.sent(); len(got) != 0 || m.review != nil {
		t.Fatalf("%s answered an approval: %q", what, got)
	}
}

func TestTypingThatOpensTheInboxMidSentenceKeepsTypingTheMessage(t *testing.T) {
	withoutSettings(t)
	m, clock := approvalModel(120, 40, map[string][]core.Approval{"r2": {shortApproval("approval_1", 1)}})
	client, service := recordingClient(t)
	m.client = client

	m = typeTimed(m, clock, "hello ", 200*time.Millisecond)
	m, _ = run(m, tea.KeyMsg{Type: tea.KeyCtrlL})
	if !m.inboxOpen {
		t.Fatal("Ctrl+L did not open the Inbox")
	}

	m = typeTimed(m, clock, "thx, please go", 200*time.Millisecond)
	noDecision(t, m, service, `typing "thx, please go" after Ctrl+L`)
	if got := string(m.drafts["w1"].text); got != "hello thx, please go" {
		t.Fatalf("the message reads %q", got)
	}
}

// TestTypingAfterAnyDialogClosedByItselfGoesToTheMessage covers every dialog
// that can close without a key: by a snapshot, or by the result of what it
// sent.
func TestTypingAfterAnyDialogClosedByItselfGoesToTheMessage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		open  func(t *testing.T, m model) model
		close func(m model) model
	}{
		{"review", func(t *testing.T, m model) model {
			m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
			if m.review == nil || m.review.approval.ID != "approval_1" {
				t.Fatal("F4 did not open the review")
			}
			return m
		}, func(m model) model {
			answered := withRequests(m)
			request := answered.Requests["r3"]
			request.Approvals = []core.Approval{{ID: "approval_1", State: "allowed", Sequence: 1}}
			answered.Requests["r3"] = request
			return deliver(m, snapshot(m, answered))
		}},
		{"question", func(t *testing.T, m model) model {
			questionRequest(&m, "r1", "Which database should I use?", inboxStart.Add(-time.Hour))
			m, _ = run(m, tea.KeyMsg{Type: tea.KeyF4})
			if m.question == nil {
				t.Fatal("F4 did not open the question")
			}
			return m
		}, func(m model) model {
			answered := withRequests(m)
			request := answered.Requests["r1"]
			request.Questions = slices.Clone(request.Questions)
			request.Questions[0].State = "answered"
			answered.Requests["r1"] = request
			return deliver(m, snapshot(m, answered))
		}},
		{"close confirmation", func(t *testing.T, m model) model {
			m, _ = run(m, tea.KeyMsg{Type: tea.KeyF1})
			if m.closeConfirmation == nil {
				t.Fatal("F1 did not ask to close the worker")
			}
			return m
		}, func(m model) model {
			closed := withRequests(m)
			closed.Workers[0].Closed = true
			return deliver(m, snapshot(m, closed))
		}},
		{"rename", func(t *testing.T, m model) model {
			m.openRename()
			return m
		}, func(m model) model {
			return deliver(m, renameResult{dialog: m.rename})
		}},
		{"model picker", func(t *testing.T, m model) model {
			m.modelPicker = &modelPicker{workerID: "w1"}
			return m
		}, func(m model) model {
			return deliver(m, modelSavedMessage{picker: m.modelPicker})
		}},
		{"restart", func(t *testing.T, m model) model {
			m.restart = &restartDialog{workerID: "w1"}
			return m
		}, func(m model) model {
			return deliver(m, restartResult{dialog: m.restart})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withoutSettings(t)
			approvals := map[string][]core.Approval{"r3": {shortApproval("approval_1", 1)}, "r2": {shortApproval("approval_2", 2)}}
			m, clock := approvalModel(120, 40, approvals)
			client, service := recordingClient(t)
			m.client = client
			m = openInbox(t, m, clock)

			m = tc.open(t, m)
			m = tc.close(m)
			if m.review != nil || m.question != nil || m.closeConfirmation != nil || m.rename != nil ||
				m.modelPicker != nil || m.restart != nil {
				t.Fatal("the dialog did not close by itself")
			}

			if tc.name == "review" || tc.name == "question" {
				find(t, m, "Esc dismiss")
				m = shortcut(m, tea.KeyEsc)
			}
			m = typeTimed(m, clock, "ok so please add", 2*time.Second)
			noDecision(t, m, service, "typing after the "+tc.name+" closed")
			if got := string(m.drafts[m.data.Workers[m.selected].ID].text); got != "ok so please add" {
				t.Fatalf("the message reads %q", got)
			}
		})
	}
}
