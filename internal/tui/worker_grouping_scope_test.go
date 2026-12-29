package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func groupingProbeTab(label string, names ...string) sessionTab {
	tab := sessionTab{info: local.SessionInfo{ID: strings.ToLower(label), Label: label}}
	tab.data.Requests = make(map[string]core.Request)
	for _, name := range names {
		id := name + "-request"
		w := core.Worker{ID: name, Status: "ready", Runtime: core.RuntimeCodex,
			WorkerIdentity: core.WorkerIdentity{Name: name, RunLabel: "Audit"},
			RequestIDs:     []string{id}, LatestRequestID: id,
			Worktree:     &core.Worktree{CommonDir: "/fixture/project/.git"},
			ListActivity: &core.TUIWorkerActivity{RequestID: id, Task: name, HasCoordinator: true},
		}
		tab.data.Workers = append(tab.data.Workers, w)
		tab.data.Requests[id] = core.Request{Receipt: core.Receipt{WorkerID: name, RequestID: id},
			Status: "completed", Reply: "Done.", ResultRead: true}
	}
	tab.workers = len(tab.data.Workers)
	return tab
}

func TestF2ScopesAndAttentionAcrossTwoPrivateSessions(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}} {
		for _, compact := range []bool{false, true} {
			t.Run(fmt.Sprintf("%dx%d/compact=%t", size[0], size[1], compact), func(t *testing.T) {
				withoutSettings(t)
				alpha := groupingProbeTab("Alpha", "Reply", "Retry", "Question")
				beta := groupingProbeTab("Beta", "Outline", "Notes", "Review")
				reply := alpha.data.Requests["Reply-request"]
				reply.ResultRead = false
				alpha.data.Requests["Reply-request"] = reply
				alpha.data.Workers[1].Status = "working"
				alpha.data.Workers[1].RequestIDs = []string{"old-failure", "Retry-request"}
				alpha.data.Requests["old-failure"] = core.Request{Status: "failed", Error: "Original failure."}
				alpha.data.Requests["Retry-request"] = core.Request{Status: "working"}
				alpha.data.Workers[2].Status = "awaiting answer"
				alpha.data.Requests["Question-request"] = core.Request{Status: "working",
					Questions: []core.Question{{ID: "format", State: "pending"}}}
				beta.data.Workers[2].Worktree = &core.Worktree{CommonDir: "/fixture/other/.git"}

				m := newTerminalModel(t.Context())
				m.width, m.height = size[0], size[1]
				m.scope, m.showAll = &local.RepositoryScope{CommonDir: "/fixture/project/.git", Name: "project"}, true
				m = deliver(m, discoveryMessage{sessions: []sessionTab{alpha, beta}})
				if compact {
					m, _ = keyOf(m, compactKey())
				}
				list := func() string {
					g := m.geometry()
					var lines []string
					for _, row := range screen(m)[g.workers.y : g.workers.y+g.workers.h] {
						lines = append(lines, ansi.Cut(row, g.workers.x, g.workers.x+g.workers.w))
					}
					return strings.Join(lines, "\n")
				}
				visible := func(want ...string) {
					t.Helper()
					fitsTheTerminal(t, m)
					text := list()
					for _, part := range want {
						if !strings.Contains(text, part) {
							t.Fatalf("worker list lacks %q:\n%s", part, text)
						}
					}
				}
				notListed := func(names ...string) {
					t.Helper()
					text := list()
					for _, name := range names {
						if strings.Contains(text, name) {
							t.Fatalf("worker list unexpectedly shows %q:\n%s", name, text)
						}
					}
				}
				allTotals := func(agents string) {
					t.Helper()
					find(t, m, "All tabs · 2 sessions")
					find(t, m, agents)
					if size[0] == 80 {
						find(t, m, "1 coord")
					} else {
						find(t, m, "1 to coordinator")
					}
					find(t, m, "0 for you")
				}
				f2 := func() { m = applySettingsInput(m, tea.KeyMsg{Type: tea.KeyF2}) }

				visible("Workers · all tabs", "Reply", "Retry", "Question", "Outline", "Notes", "Review")
				allTotals("6 agents")
				f2()
				visible("Tab Alpha · run", "▾ Audit", "Reply", "Retry", "Question")
				notListed("Outline", "Notes", "Review")
				allTotals("6 agents")

				f2()
				visible("Tab Alpha · state", "▾ To coordinator", "▾ Unread results", "✕• 2", "Ask coordinator")
				notListed("Outline", "Notes", "Review")
				assertAbsent(t, m, "▾ For you", "▾ Owner unknown")
				allTotals("6 agents")
				m.selectWorker(0)
				unread := m.sectionKey(0)
				m = shortcut(m, tea.KeyCtrlG)
				visible("▸ Unread results", "✕• 2")
				notListed("Reply", "Retry")
				f2()
				visible("Tab Alpha · flat", "Reply", "Retry", "Question")
				notListed("Outline", "Notes", "Review")
				allTotals("6 agents")
				f2()
				f2()
				f2()
				visible("▸ Unread results")
				if !m.foldedSections[unread] {
					t.Fatal("F2 lost the unread section's fold")
				}
				m = shortcut(m, tea.KeyTab)
				visible("Tab Beta · state", "Outline", "Review")
				allTotals("6 agents")
				m = shortcut(m, tea.KeyF12)
				allTotals("5 agents")
				notListed("Review")
				m = shortcut(m, tea.KeyShiftTab)
				visible("Tab Alpha · state", "▸ Unread results", "✕• 2")
				if m.data.Requests["Reply-request"].ResultRead || m.data.Requests["old-failure"].ResultRead ||
					m.readResults["Reply-request"] || m.readResults["old-failure"] || m.focusedResult != "" {
					t.Fatal("navigation marked an unread result read")
				}
				m = shortcut(m, tea.KeyCtrlG)
				m.selectWorker(1)
				m.openResult("old-failure")
				visible("▾ Unread results", "• 1", "▾ Working")
				if !m.readResults["old-failure"] || m.readResults["Reply-request"] || m.sectionKey(1).value != "Working" {
					t.Fatal("reading the earlier failure must leave the reply unread and move the retry to Working")
				}

				m.requested = "beta"
				m.switchSession("beta")
				find(t, m, "Current tab · 1 session · 2 agents")
				visible("Tab only · Beta")
				assertAbsent(t, m, "1 coord", "1 to coordinator", "All tabs")
			})
		}
	}
}

func TestStateGroupingRoutesPendingQuestionsAndApprovals(t *testing.T) {
	for _, test := range []struct {
		name        string
		coordinator bool
		request     core.Request
		label       string
	}{
		{"approval", false, core.Request{Approvals: []core.Approval{{State: "pending"}}}, "For you"},
		{"secret question", true, core.Request{Questions: []core.Question{{State: "pending", Secret: true}}}, "For you"},
		{"secret prompt", true, core.Request{Questions: []core.Question{{State: "pending",
			Prompts: []worker.QuestionPrompt{{IsSecret: true}}}}}, "For you"},
		{"coordinator question", true, core.Request{Questions: []core.Question{{State: "pending"}}}, "To coordinator"},
		{"unassigned question", false, core.Request{Questions: []core.Question{{State: "pending"}}}, "Owner unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.request.Status = "working"
			m := oneWorkerModel("working", test.request)
			m.settings = &local.TUISettings{WorkerGrouping: local.GroupByState}
			m.data.Workers[0].ListActivity = &core.TUIWorkerActivity{RequestID: "r", HasCoordinator: test.coordinator}
			section := m.workerSections()[0]
			if section.label != test.label || len(section.workers) != 1 {
				t.Fatalf("section = %q with %d workers, want %q with one worker", section.label, len(section.workers), test.label)
			}
			find(t, m, "▾ "+test.label)
		})
	}
}
