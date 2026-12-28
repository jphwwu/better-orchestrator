package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestMainListShowsWhichReviewEachSubagentRuns(t *testing.T) {
	m := flatTestModel(80, 30)
	m.sessions[0].subagents = []local.ClaudeSubagent{
		{ID: "agent-1", Type: "general-purpose", Description: "Review cleanup script"},
		{ID: "agent-2", Type: "general-purpose", Description: "Review permissions"},
	}

	assertOrder(t, m, "Claude subagents", "Review cleanup script", "Review permissions")
	list := ansi.Strip(strings.Join(m.workerList(25, m.geometry()), "\n"))
	for _, agent := range m.sessions[0].subagents {
		if !strings.Contains(list, agent.Description) {
			t.Fatalf("25-column list omits %q:\n%s", agent.Description, list)
		}
	}

	m = shortcut(m, tea.KeyDown) // Last worker.
	for i, agent := range m.sessions[0].subagents {
		m = shortcut(m, tea.KeyDown)
		find(t, m, "▌ "+agent.Description)
		find(t, m, "Type · general-purpose")
		find(t, m, "Description · "+agent.Description)
		find(t, m, "Agent ID · "+agent.ID)
		fitsTheTerminal(t, m)

		// In a short terminal the status shares the name line.
		short := m
		short.height = 7
		ending := []string{"script", "permissions"}[i]
		_, row := find(t, short, "▌ ● Review")
		if !strings.Contains(screen(short)[row], ending) {
			t.Fatalf("single-line entry lost %q: %q", ending, screen(short)[row])
		}
	}
}

func TestMainListKeepsSubagentIDsVisibleWhenNamesMatch(t *testing.T) {
	for _, description := range []string{"", "Review permissions", "確認する変更をレビューする"} {
		for _, height := range []int{7, 30} {
			m := flatTestModel(80, height)
			m.sessions[0].subagents = []local.ClaudeSubagent{
				{ID: "agent-a1234", Type: "general-purpose", Description: description},
				{ID: "agent-b1234", Type: "general-purpose", Description: description},
			}
			m.selectClaudeSubagent("agent-a1234")
			for _, tail := range []string{"a1234", "b1234"} {
				_, row := find(t, m, " · "+tail)
				line := screen(m)[row]
				if !strings.Contains(line, "▌") || (height == 7 && !strings.Contains(line, "●")) {
					t.Fatalf("missing selection or compact status for %q: %q", description, line)
				}
				fitsTheTerminal(t, m)
				m = shortcut(m, tea.KeyDown)
			}
		}
	}
}

func TestMainListDistinguishesSubagentStatesOnOneLine(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		state, glyph        string
		lastEvent, finished time.Time
	}{
		{"running", "●", now, time.Time{}},
		{"finished", "○", now, now},
		{"unknown", "?", now.Add(-3 * time.Hour), time.Time{}},
	} {
		t.Run(tc.state, func(t *testing.T) {
			m := flatTestModel(80, 7)
			m.sessions[0].subagents = []local.ClaudeSubagent{{
				ID: "agent", Description: "Review cleanup script",
				LastEventAt: tc.lastEvent, FinishedAt: tc.finished,
			}}
			m.selectClaudeSubagent("agent")
			list := ansi.Strip(strings.Join(m.workerList(25, m.geometry()), "\n"))
			if !strings.Contains(list, "▌ "+tc.glyph+" Review cleanup script") {
				t.Fatalf("25-column list does not show the %s state beside the name:\n%s", tc.state, list)
			}
		})
	}
}
