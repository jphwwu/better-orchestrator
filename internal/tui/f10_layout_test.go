package tui

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestF10PagesPreserveWidePathsPatchesAndFullRevisionIdentifiers(t *testing.T) {
	m := testModel(80, 24)
	w := &m.data.Workers[0]
	w.LatestRequestID, w.Status = "r2", "ready"
	revision := core.RequestRevision{
		Head: strings.Repeat("a", 39) + "0", Tree: strings.Repeat("b", 39) + "1", Changes: strings.Repeat("c", 63) + "2",
	}
	r := m.data.Requests["r2"]
	r.Status, r.FinishedRevision = "completed", revision
	r.Check = &core.CheckRun{Status: "failed", Revision: revision, Commands: []core.CheckCommandResult{
		{Command: "grep Hello greet.py", ExitCode: 1, Output: strings.Repeat("long diagnostic\n", 26) + "End of diagnostic"},
	}}
	m.data.Requests["r2"] = r

	widePath := "src/" + strings.Repeat("界", 36) + "/example.txt"
	patch := "+" + strings.Repeat("語", 65) + "-end"
	data := core.WorktreeChanges{
		Revision: revision, Committed: core.ChangeSet{Files: []string{"greet.py", widePath}, Patch: "+print(\"Hi\")\n" + patch},
		Staged:    core.ChangeSet{Files: []string{"staged.txt"}, Patch: "+staged"},
		Untracked: []string{"loose.txt"},
	}
	inspection := &core.RequestChanges{WorkerID: w.ID, RequestID: "r2", RequestStatus: r.Status,
		Worktree: data, FinishedRevision: revision, Check: r.Check,
		Acceptance: core.Acceptance{CheckMatch: "verified", Blockers: []string{"check failed"}, NextAction: "Inspect the check."},
		Transfer:   core.TransferEvidence{Match: "verified", HeadTree: revision.Tree, Tree: revision.Tree},
	}
	m.changes = &worktreeReview{workerID: w.ID, data: data, inspection: inspection}

	area := m.geometry().history
	width := worktreeChangesWidth(area)
	all := m.worktreeChangesLines(width)
	first := strings.Join(m.visibleWorktreeChanges(area), "\n")
	if !strings.Contains(first, "grep Hello greet.py · exit 1") || strings.Contains(first, revision.Head) {
		t.Fatalf("unexpected opening page:\n%s", first)
	}

	// Walk the pages exactly as Ctrl+D does, including the final overlapping
	// page. Both markers share the frame with a line that may fill its width.
	seen := make([]bool, len(all))
	for {
		start := m.changes.offset
		for i, styled := range m.visibleWorktreeChanges(area) {
			line := ansi.Strip(styled)
			line = strings.TrimSuffix(strings.TrimSuffix(line, "↑"), "↓")
			if ansi.StringWidth(styled) > area.w-4 || strings.TrimRight(line, " ") != strings.TrimRight(ansi.Strip(all[start+i]), " ") {
				t.Fatalf("line %d clipped or changed: %q, want %q", start+i, line, all[start+i])
			}
			seen[start+i] = true
		}
		m = shortcut(m, tea.KeyCtrlD)
		if m.changes.offset == start {
			break
		}
	}
	if slices.Contains(seen, false) {
		t.Fatal("Ctrl+D skipped evidence")
	}
	text := ansi.Strip(strings.Join(all, ""))
	for _, want := range []string{strconv.QuoteToGraphic(widePath), patch, "+staged",
		"Untracked · names only", "End of diagnostic", revision.Head, revision.Tree, revision.Changes} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in paged evidence:\n%s", want, strings.Join(all, "\n"))
		}
	}
}

func TestF10CanLeaveAnUnansweredLoadAndShowOlderServicePatches(t *testing.T) {
	m := flatTestModel(110, 30)
	m.data.Workers[0].Worktree = &core.Worktree{Path: "/src/api"}
	m.data.Workers[1].Worktree = &core.Worktree{Path: "/src/docs"}
	m.data.Workers[1].Role = "writing"
	m.data.Workers[1].LatestRequestID = "r3"
	m.client = &local.Client{}
	m = typeText(m, "Draft for the first worker")
	m = shortcut(m, tea.KeyF10)
	pending := m.changes.load
	find(t, m, "Inspecting worktree…")

	m = shortcut(m, tea.KeyEsc)
	m = shortcut(m, tea.KeyDown)
	m = shortcut(m, tea.KeyF10)
	if m.changes == nil || m.changes.workerID != "w2" {
		t.Fatal("an unanswered load intercepted the worker change")
	}
	data := core.WorktreeChanges{Committed: core.ChangeSet{Files: []string{"legacy.txt"}, Patch: "+legacy patch"}}
	m = deliver(m, worktreeChangesMessage{load: m.changes.load, data: data, inspection: &core.RequestChanges{Worktree: data}})
	m = deliver(m, worktreeChangesMessage{load: pending, data: core.WorktreeChanges{Path: "/late/first-worker"}})

	find(t, m, "Acceptance unavailable · update the service")
	find(t, m, "legacy.txt")
	find(t, m, "+legacy patch")
	if strings.Contains(m.View(), "/late/first-worker") || m.changes.workerID != "w2" {
		t.Fatal("the late inspection replaced the current worker's changes")
	}
	m = shortcut(m, tea.KeyEsc)
	m = shortcut(m, tea.KeyUp)
	find(t, m, "Draft for the first worker")
	if len(m.readingResults) != 0 || len(m.readResults) != 0 {
		t.Fatal("inspecting changes confirmed a result")
	}
}
