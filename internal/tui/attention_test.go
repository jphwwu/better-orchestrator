package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestAttentionCyclesAcrossSessionsWithoutLosingTheDraft(t *testing.T) {
	m := testModel(64, 28)
	start := time.Unix(100, 0)
	reply := m.data.Requests["r1"]
	reply.FinishedAt = start
	m.data.Requests["r1"] = reply
	later := m.data.Requests["r3"]
	later.ResultRead = true
	m.data.Requests["r3"] = later
	question := m.data.Requests["r2"]
	question.Questions = []core.Question{{ID: "question-one", RequestedAt: start.Add(2 * time.Second), State: "pending",
		Prompts: []codex.QuestionPrompt{{ID: "choice", Question: "Which output format?"}}}}
	m.data.Requests["r2"] = question
	m.data.Workers[0].Status = "awaiting answer"

	m.sessions[0].data = m.data
	m.sessions[1].data = core.Snapshot{
		Workers: []core.Worker{{ID: "w3", Repository: "/src/site", Status: "awaiting approval", RequestIDs: []string{"r4"}}},
		Requests: map[string]core.Request{"r4": {Receipt: core.Receipt{WorkerID: "w3", RequestID: "r4"},
			Approvals: []core.Approval{{ID: "approval-oldest", State: "pending", RequestedAt: start.Add(time.Second)}}}},
	}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Draft for API worker")})
	m = next.(model)
	// Both sessions have one worker that needs the user: a question here, an approval there.
	if header := screen(m)[0]; strings.Count(header, "◉1") != 2 {
		t.Fatalf("tabs do not count the workers that need the user: %q", header)
	}

	m = shortcut(m, tea.KeyF3)
	find(t, m, "Review approval")
	find(t, m, "approval-oldest")

	x, y := find(t, m, "F3 attention")
	next, _ = m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = next.(model)
	find(t, m, "Which output format?")

	m = shortcut(m, tea.KeyF3)
	find(t, m, "Done.")
	find(t, m, "Draft for API worker")
	if strings.Contains(screen(m)[0], "•1") {
		t.Fatalf("opening the reply left the unread marker on its session: %s", screen(m)[0])
	}

	m = shortcut(m, tea.KeyF3)
	find(t, m, "approval-oldest")
}

func TestAttentionShowsTheEmptyState(t *testing.T) {
	m := testModel(52, 22)
	for id, result := range m.data.Requests {
		result.ResultRead = true
		m.data.Requests[id] = result
	}

	// Nothing needs the user, so the footer has no attention key; the help's
	// entry and the key itself still answer.
	next := shortcut(m, tea.KeyF3)
	find(t, next, "No items need attention")
}

func TestAttentionEmptyNoticeClearsAsTheDecisionBecomesVisible(t *testing.T) {
	for _, test := range []struct {
		name     string
		inbox    bool
		otherTab bool
		approval bool
	}{
		{name: "question on main"},
		{name: "approval on main", approval: true},
		{name: "question in Inbox", inbox: true},
		{name: "approval in Inbox", inbox: true, approval: true},
		{name: "question in another session", otherTab: true},
		{name: "approval in another session from Inbox", inbox: true, otherTab: true, approval: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := testModel(80, 24)
			m.inboxOpen = test.inbox
			m.frame = &terminalFrame{}
			m.readResults = map[string]bool{"r1": true, "r3": true}
			m = typeText(m, "Keep this draft")
			m = shortcut(m, tea.KeyF3)
			find(t, m, "No items need attention")

			m = deliver(m, snapshot(m, withRequests(m)))
			m = deliver(m, snapshotMessage{sessionID: m.current, unchanged: true})
			find(t, m, "No items need attention")

			data := withRequests(m)
			waiting := data.Requests["r2"]
			decision := "Which output format?"
			if test.approval {
				waiting.Approvals = []core.Approval{shortApproval("approval-new", 1)}
				decision = "approval-new"
			} else {
				waiting.Questions = []core.Question{{ID: "question-new", State: "pending",
					Prompts: []codex.QuestionPrompt{{ID: "format", Question: decision}}}}
			}
			data.Requests["r2"] = waiting
			if test.otherTab {
				m.sessions[0].data = m.data
				tabs := append([]sessionTab(nil), m.sessions...)
				tabs[1].data = data
				m = deliver(m, discoveryMessage{sessions: tabs})
			} else {
				m = deliver(m, snapshot(m, data))
			}
			if text := strings.Join(screen(m), "\n"); strings.Contains(text, "No items need attention") {
				t.Errorf("the decision arrived under the old notice:\n%s", text)
			}
			if m.review != nil || m.question != nil {
				t.Fatal("a snapshot opened a decision without F3")
			}
			m = shortcut(m, tea.KeyF3)
			if test.otherTab && m.current != "b" {
				t.Fatalf("F3 selected %q, want the session with the decision", m.current)
			}
			find(t, m, decision)
			if test.otherTab && len(m.drafts["w1"].text) != 0 {
				t.Fatal("the other session exposed the original draft")
			}
			if string(m.messagesFor("a").drafts["w1"].text) != "Keep this draft" || len(m.readResults) != 2 || !m.readResults["r1"] || !m.readResults["r3"] {
				t.Fatal("the snapshot or F3 changed the draft or read state")
			}
		})
	}
}

func TestAttentionEmptyNoticeStaysGoneAcrossTwoFastUpdates(t *testing.T) {
	m := testModel(80, 24)
	m.readResults = map[string]bool{"r1": true, "r3": true}
	m = shortcut(m, tea.KeyF3)
	find(t, m, "No items need attention")

	data := withRequests(m)
	waiting := data.Requests["r2"]
	waiting.Questions = []core.Question{{ID: "question-new", State: "pending", RequestedAt: time.Unix(1, 0),
		Prompts: []codex.QuestionPrompt{{ID: "format", Question: "Which output format?"}}}}
	data.Requests["r2"] = waiting
	m = deliver(m, snapshot(m, data))

	data = withRequests(m)
	waiting.Approvals = []core.Approval{shortApproval("approval-new", 2)}
	data.Requests["r2"] = waiting
	m = deliver(m, snapshot(m, data))
	if strings.Contains(strings.Join(screen(m), "\n"), "No items need attention") {
		t.Fatal("the empty notice came back on the next update")
	}

	m = shortcut(m, tea.KeyF3)
	find(t, m, "Which output format?")
	m = shortcut(m, tea.KeyF3)
	find(t, m, "approval-new")
}
