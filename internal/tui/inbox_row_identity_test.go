package tui

// Acceptance cases for telling the rows of the narrow Inbox apart:
//
//  1. At 80 columns two subagents of the same type with different descriptions
//     differ in the list; the detail view keeps type, description and ID.
//  2. A question and an approval differ by their text alone at 80 columns, and
//     at 50 columns selection and full details stay reachable.
//  3. At 150 columns unused room shows more text, no row overflows, and long
//     names, wide characters and missing descriptions are covered.
//  4. Order, filter, keyboard selection and the F9 column choice stay, and the
//     model family stays readable while the MODEL column shows.

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// reviewersModel is inboxGroupsModel with two general-purpose subagents.
func reviewersModel(width, height int) model {
	m := inboxGroupsModel(width, height)
	agents := m.sessions[0].subagents
	agents[0].Type, agents[0].Description = "general-purpose", "Review cleanup script"
	agents[1].Type, agents[1].Description = "general-purpose", "Critical review"

	return m
}

// subagentNames are the NAME cells of the subagent rows, in screen order.
func subagentNames(t *testing.T, m model) []string {
	t.Helper()
	var names []string
	below := false
	for _, line := range screen(m) {
		switch {
		case strings.HasPrefix(line, "Claude subagents"):
			below = true
		case strings.HasPrefix(line, "╭"):
			below = false
		case below:
			end := max(strings.LastIndex(line, " running "), strings.LastIndex(line, " finished "))
			if end < 0 {
				t.Fatalf("%d columns: a subagent row without a state: %q", m.width, line)
			}
			// The marker and the glyph are the first five cells.
			names = append(names, strings.TrimSpace(string([]rune(line[:end])[5:])))
		}
	}

	return names
}

func assertDistinct(t *testing.T, m model, names []string) {
	t.Helper()
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			t.Errorf("%d columns: two rows read %q:\n%s", m.width, name, strings.Join(screen(m), "\n"))
		}
		seen[name] = true
	}
}

func TestInboxTellsSubagentsOfOneTypeApartAt80Columns(t *testing.T) {
	withoutSettings(t)
	m := reviewersModel(80, 60)

	names := subagentNames(t, m)
	if len(names) != 2 || !strings.HasPrefix(names[0], "Review") || !strings.HasSuffix(names[0], "script") || names[1] != "Critical review" {
		t.Fatalf("names = %q, want the two descriptions:\n%s", names, strings.Join(screen(m), "\n"))
	}
	fitsTheTerminal(t, m)

	for _, tc := range []struct{ id, description string }{
		{"agent-run", "Review cleanup script"},
		{"agent-done", "Critical review"},
	} {
		m.selectClaudeSubagent(tc.id)
		find(t, m, "Type · general-purpose")
		find(t, m, "Description · "+tc.description)
		find(t, m, "Agent ID · "+tc.id)
	}
}

func TestInboxTellsSubagentsApartWithoutDifferentDescriptions(t *testing.T) {
	for _, tc := range []struct {
		name         string
		types        [2]string
		descriptions [2]string
	}{
		{"no descriptions", [2]string{"general-purpose", "general-purpose"}, [2]string{"", ""}},
		{"short type, no descriptions", [2]string{"Plan", "Plan"}, [2]string{"", ""}},
		{"the same description", [2]string{"general-purpose", "general-purpose"}, [2]string{"Critical review", "Critical review"}},
		{"no types", [2]string{"", ""}, [2]string{"Critical review", "Critical review"}},
		{"long types that share both ends", [2]string{"review-of-the-api-agent", "review-of-the-web-agent"}, [2]string{"", ""}},
	} {
		for _, width := range []int{50, 80, 150} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, width), func(t *testing.T) {
				withoutSettings(t)
				m := reviewersModel(width, 60)
				for index := range m.sessions[0].subagents {
					agent := &m.sessions[0].subagents[index]
					agent.ID = fmt.Sprintf("a3f9c2e17b04d5%d", index)
					agent.Type, agent.Description = tc.types[index], tc.descriptions[index]
				}

				names := subagentNames(t, m)
				if len(names) != 2 {
					t.Fatalf("names = %q", names)
				}
				assertDistinct(t, m, names)
				fitsTheTerminal(t, m)
			})
		}
	}
}

func TestInboxTellsDescriptionsApartThatDifferInOnePlace(t *testing.T) {
	for _, descriptions := range [][2]string{
		{"Review the cleanup script for macOS", "Review the cleanup script for Linux"},
		{"Parser: check every error path again", "Writer: check every error path again"},
		{"Review the old cleanup script again", "Review the new cleanup script again"},
	} {
		withoutSettings(t)
		m := reviewersModel(80, 60)
		m.sessions[0].subagents[0].Description = descriptions[0]
		m.sessions[0].subagents[1].Description = descriptions[1]

		assertDistinct(t, m, subagentNames(t, m))
		fitsTheTerminal(t, m)
	}
}

func TestInboxKeepsTheTypeOfASubagentWithoutASibling(t *testing.T) {
	withoutSettings(t)
	m := inboxGroupsModel(80, 60)
	m.sessions[0].subagents[1].Type, m.sessions[0].subagents[1].Description = "general-purpose", ""

	names := subagentNames(t, m)
	if len(names) != 2 || !strings.HasPrefix(names[0], "Explore · ") || names[1] != "general-purpose" {
		t.Fatalf("names = %q, want each type and no ID", names)
	}
}

func TestInboxGivesASubagentNameTheUnusedRoom(t *testing.T) {
	withoutSettings(t)
	m := reviewersModel(150, 60)
	find(t, m, "general-purpose · Review cleanup script")
	find(t, m, "general-purpose · Critical review")

	// Longer than the fifth of the width a name is otherwise held to.
	m.settings = &local.TUISettings{HiddenWorkerColumns: "model,role,runtime,branch"}
	description := "Review the cleanup script and every caller of it"
	m.sessions[0].subagents[0].Description = description
	find(t, m, "general-purpose · "+description)
	fitsTheTerminal(t, m)
}

func TestSubagentNamesTakeOnlyRoomNoColumnNeeds(t *testing.T) {
	withoutSettings(t)
	for width := 50; width <= 200; width++ {
		m := mixedModel(width)
		m.sessions[0].subagents = []local.ClaudeSubagent{{ID: "agent", Type: "general-purpose",
			Description: strings.Repeat("a very long description ", 8), StartedAt: time.Now()}}

		columns := m.workerColumns()
		got := fitColumns(columns, width)
		columns[1].wanted = 0
		want := fitColumns(columns, width)
		if len(got) != len(want) {
			t.Fatalf("width %d: %d columns with spare room given, %d without", width, len(got), len(want))
		}
		for index := range got {
			if index != 1 && (got[index].title != want[index].title || got[index].width != want[index].width) {
				t.Errorf("width %d: %s has %d cells, %d before the spare room went to NAME", width, got[index].title, got[index].width, want[index].width)
			}
		}
		fitsTheTerminal(t, m)
		find(t, m, "sol 6.2")
	}
}

func TestInboxSubagentRowsNeverOverflow(t *testing.T) {
	withoutSettings(t)
	agents := []local.ClaudeSubagent{
		{ID: "a1111111", Type: "general-purpose", Description: strings.Repeat("宽字符描述", 12)},
		{ID: "a2222222", Type: "general-purpose", Description: strings.Repeat("宽字符描述", 12)},
		{ID: "a3333333", Type: "general-purpose"},
		{ID: "a4444444", Type: "general-purpose"},
		{ID: "a5555555", Type: strings.Repeat("长名字", 10), Description: "x"},
		{ID: "a6666666", Description: "\x1b[31mevil\x1b[0m \u202eright to left"},
		{ID: "a7777777"},
	}
	for index := range agents {
		agents[index].StartedAt, agents[index].LastEventAt = time.Now(), time.Now()
	}

	for width := 50; width <= 200; width++ {
		m := inboxGroupsModel(width, 90)
		m.sessions[0].subagents = agents

		names := subagentNames(t, m)
		if len(names) != len(agents) {
			t.Fatalf("width %d: %d rows", width, len(names))
		}
		assertDistinct(t, m, names)
		fitsTheTerminal(t, m)
		if t.Failed() {
			return
		}
	}
}

func TestSubagentLabelsStayWithinTheirWidth(t *testing.T) {
	agents := []local.ClaudeSubagent{
		{ID: "a1111111", Type: "general-purpose", Description: "宽字符描述宽字符描述"},
		{ID: "a2222222", Type: "general-purpose", Description: "宽字符描述宽字符描述"},
		{ID: "b1111111", Type: "宽宽宽宽宽宽宽宽宽宽"},
		{ID: "b2222222", Type: "宽宽宽宽宽宽宽宽宽宽"},
	}
	for width := 1; width <= 60; width++ {
		labels := subagentLabels(agents, width)
		for index, label := range labels {
			if got := lipgloss.Width(label); got > width {
				t.Errorf("width %d: label %d %q takes %d cells", width, index, label, got)
			}
		}
		if width >= 8 {
			sorted := slices.Sorted(slices.Values(labels))
			if len(slices.Compact(sorted)) != len(agents) {
				t.Errorf("width %d: labels %q repeat", width, labels)
			}
		}
	}
}

func TestInboxKeepsSubagentRowsAndColumnChoiceWithFilterAndFolds(t *testing.T) {
	for _, width := range []int{150, 80} {
		withoutSettings(t)
		m := reviewersModel(width, 60)
		before := subagentNames(t, m)
		m.foldedSections = map[workerSectionKey]bool{{sessionID: m.current, mode: local.GroupByConversation, value: "first"}: true}
		m.settings = &local.TUISettings{HiddenWorkerColumns: "model"}
		m.reconcileWorkerSections()

		names := subagentNames(t, m)
		assertDistinct(t, m, names)
		assertOrder(t, m, "▸ First", "▾ Second", "▾ No conversation", "Claude subagents", "Review", "Critical")
		assertAbsent(t, m, "MODEL")

		// A name does not change when the filter hides its sibling.
		m.inboxNeedsReading = true
		if filtered := subagentNames(t, m); len(filtered) != 1 || filtered[0] != before[0] {
			t.Errorf("%d columns: filtered names = %q, want %q", width, filtered, before[0])
		}
		fitsTheTerminal(t, m)
	}
}

func TestInboxSubagentsStaySelectableByKeyboardAt50Columns(t *testing.T) {
	withoutSettings(t)
	m := reviewersModel(50, 60)
	m.selectWorker(workerIndexByID(m, "unowned"))

	m = shortcut(m, tea.KeyDown)
	find(t, m, "▌ ●  Review")
	find(t, m, "Description · Review cleanup script")
	find(t, m, "Agent ID · agent-run")
	m = shortcut(m, tea.KeyDown)
	find(t, m, "▌ ○  Critical review")
	find(t, m, "Type · general-purpose")
	find(t, m, "Agent ID · agent-done")
}

// Both waiting states read differently without color, with the pending request
// loaded and, before it is, from the worker's status alone.
func TestInboxQuestionAndApprovalReadDifferentlyWithoutColor(t *testing.T) {
	for _, width := range []int{80, 50} {
		for _, loaded := range []bool{true, false} {
			t.Run(fmt.Sprintf("%d/loaded=%v", width, loaded), func(t *testing.T) {
				withoutSettings(t)
				m := testModel(width, 40)
				m.inboxOpen = true
				m.data.Workers[0].Name, m.data.Workers[0].Status = "first scan", "awaiting approval"
				m.data.Workers[1].Name, m.data.Workers[1].Status = "second scan", "awaiting answer"
				m.data.Workers[1].LatestRequestID = "r3"
				approval, question := "awaiting approval", "awaiting answer"
				if loaded {
					request := m.data.Requests["r2"]
					request.Approvals = []core.Approval{shortApproval("approval_1", 1)}
					m.data.Requests["r2"] = request
					// The oldest card, so that F4 opens it.
					questionRequest(&m, "r3", "Which database should I use?", inboxStart.Add(-20*time.Minute))
					approval, question = "review approval", "answer question"
				}

				_, y := find(t, m, "NAME")
				rows := strings.Join(screen(m)[y+1:], "\n")
				for _, want := range [][2]string{{"first scan", approval}, {"second scan", question}} {
					if !slices.ContainsFunc(strings.Split(rows, "\n"), func(line string) bool {
						return strings.Contains(line, want[0]) && strings.Contains(line, want[1])
					}) {
						t.Errorf("no row shows %q with %q:\n%s", want[0], want[1], rows)
					}
				}

				m.selectWorker(1)
				find(t, m, "▌ ◉  second scan")
				if loaded {
					find(t, shortcut(m, tea.KeyF4), "Which database should I use?")
				}
				fitsTheTerminal(t, m)
			})
		}
	}
}

// Worker names share the cut, so a wide character across it must not add a cell.
func TestWorkerNamesWithWideCharactersStayWithinTheirWidth(t *testing.T) {
	for _, name := range []string{"宽字符描述宽字符描述", "a宽b字c符d描e述f宽g字h符", "review 🧪 cleanup 🧪 script"} {
		for width := 1; width <= lipgloss.Width(name)+1; width++ {
			if got := fitWorkerName(name, width); lipgloss.Width(got) > width {
				t.Errorf("width %d: %q takes %d cells", width, got, lipgloss.Width(got))
			}
		}
	}
}
