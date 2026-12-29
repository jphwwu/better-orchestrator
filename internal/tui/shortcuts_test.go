package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCancelShortcutWorksFromWorktreeChanges(t *testing.T) {
	m := testModel(50, 20)
	m.changes = &worktreeReview{workerID: "w1"}

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	updated := next.(model)
	if !asksToCancel(updated, "w1") || cmd != nil {
		t.Fatal("Ctrl+K in the worktree diff did not ask to cancel the selected worker")
	}

	next, cmd = updated.Update(tea.KeyMsg{Type: tea.KeyEnter})
	updated = next.(model)
	if _, pending := updated.cancellations["w1"]; !pending || cmd == nil {
		t.Fatal("Enter did not cancel the selected worker")
	}
	if updated.changes != nil {
		t.Fatal("the worktree diff hid the cancellation status")
	}
}

func TestCancelButtonIsClickableInNarrowTerminal(t *testing.T) {
	for _, state := range []string{"working", "awaiting approval"} {
		t.Run(state, func(t *testing.T) {
			m := testModel(50, 20)
			m.data.Workers[0].Status = state
			if state == "awaiting approval" {
				request := m.data.Requests["r2"]
				request.Approvals = []core.Approval{{ID: "approval_1", State: "pending"}}
				m.data.Requests["r2"] = request
			}

			for _, button := range m.footerPlaced() {
				if button.action != "cancel" {
					continue
				}

				next, cmd := m.Update(tea.MouseMsg{X: button.x, Y: m.height - m.footerHeight(), Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
				if !asksToCancel(next.(model), "w1") || cmd != nil {
					t.Fatal("clicking Cancel worker did not ask to cancel the selected worker")
				}
				return
			}

			t.Fatal("the narrow footer omitted Cancel worker")
		})
	}
}

func TestCancelIdleWorkerReportsNoPendingRequests(t *testing.T) {
	m := testModel(50, 20)
	m.selectWorker(1)
	m = shortcut(m, tea.KeyCtrlK)

	next, _ := m.Update(canceledMessage{sessionID: m.current, workerID: "w2"})
	find(t, next.(model), "No active or queued requests")
}

func shortcut(m model, key tea.KeyType) model {
	next, _ := m.Update(tea.KeyMsg{Type: key})
	return next.(model)
}

func TestControlKeysNavigateSummariesAndToolGroups(t *testing.T) {
	m := testModel(120, 30)
	request := m.data.Requests["r1"]
	request.ToolGroups = append(request.ToolGroups, core.ToolGroup{
		TurnID: "t", ItemID: "second", Kind: "exec", Call: "git status", Status: "completed",
	})
	m.data.Requests["r1"] = request

	// Folded, the request has one stop: its summary.
	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ 2 steps")
	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ 2 steps")

	// Expanded, the stops are the summary and each of its groups.
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▾ 2 steps")
	find(t, m, "  ▸ exec go test")
	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ exec go test")
	m = shortcut(m, tea.KeyCtrlN)
	find(t, m, "› ▸ exec git status")
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▾ exec git status")
	find(t, m, "Call git status")
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▸ exec git status")
	m = shortcut(m, tea.KeyCtrlP)
	find(t, m, "› ▸ exec go test")
	m = shortcut(m, tea.KeyCtrlP)
	find(t, m, "› ▾ 2 steps")

	// Folding the summary hides the groups again, and they leave the key order.
	m = shortcut(m, tea.KeyCtrlO)
	find(t, m, "› ▸ 2 steps")
	if text := strings.Join(screen(m), "\n"); strings.Contains(text, "exec git status") {
		t.Fatalf("a folded summary still shows its groups:\n%s", text)
	}
}

func TestControlKeysPageThroughConversation(t *testing.T) {
	m := testModel(80, 24)
	request := m.data.Requests["r2"]
	request.Reply = strings.Repeat("Earlier reply text\n", 40) + "End of the conversation"
	m.data.Requests["r2"] = request
	m.historySections = map[historySectionKey]historySectionMode{m.historyKey("w1", "r2", historyReply): historyFull}
	find(t, m, "End of the conversation")

	m = shortcut(m, tea.KeyCtrlU)
	if strings.Contains(strings.Join(screen(m), "\n"), "End of the conversation") {
		t.Fatal("Ctrl+U did not scroll back from the end of the conversation")
	}
	m = shortcut(m, tea.KeyCtrlD)
	find(t, m, "End of the conversation")
}

func TestControlKeysPageThroughApprovalAndCleanup(t *testing.T) {
	m := testModel(80, 9)
	m.openApproval(0, "r2", core.Approval{
		ID: "approval_1", State: "pending",
		Operation: codex.Operation{Kind: "fileChange", Changes: []codex.FileChange{
			{Path: "README.md", Diff: strings.Repeat("+line\n", 20)},
		}},
	})
	find(t, m, "Ctrl+D for remaining details")
	for range 10 {
		m = shortcut(m, tea.KeyCtrlD)
	}
	find(t, m, "Allow once")
	m = shortcut(m, tea.KeyCtrlU)
	find(t, m, "Ctrl+D for remaining details")

	m.review = nil
	m.cleanup = &cleanupReview{workerID: "w1", preview: core.CleanupPreview{
		Path: "/src/api", Branch: "worker", Head: "head", Token: "preview",
		Changes: strings.Split(strings.Repeat("changed file\n", 20), "\n"),
	}}
	find(t, m, "Ctrl+U/D scroll")
	for range 10 {
		m = shortcut(m, tea.KeyCtrlD)
	}
	find(t, m, "Remove worktree")
	m = shortcut(m, tea.KeyCtrlU)
	if strings.Contains(strings.Join(screen(m), "\n"), "Remove worktree") {
		t.Fatal("removal is still offered before the end of the cleanup review")
	}
}
