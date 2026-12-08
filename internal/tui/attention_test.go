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
