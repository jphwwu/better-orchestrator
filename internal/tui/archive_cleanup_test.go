package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestArchivedCleanupRoutesFooterAndPreservesTranscriptPosition(t *testing.T) {
	m := testModel(50, 22)
	const workerID = "archived-writing-worker"
	const worktree = "/tmp/retained-checkout"
	m.archive = &archiveView{reading: true, offset: 2, workers: []local.ArchivedWorker{{
		ArchivedConversation: core.ArchivedConversation{Worker: core.Worker{
			ID: workerID, Closed: true, Worktree: &core.Worktree{Path: worktree},
		}},
	}}}

	x, y := find(t, m, "F6 cleanup")
	m = click(m, x, y)
	find(t, m, "Review worktree cleanup")
	if m.cleanup == nil || m.cleanup.workerID != workerID {
		t.Fatal("cleanup did not target the archived worker")
	}

	next, _ := m.Update(cleanupPreviewMessage{
		review:  m.cleanup,
		preview: core.CleanupPreview{Path: worktree, Branch: "writing", Token: "review"},
	})
	m = next.(model)
	_, pasted := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}, Paste: true})
	if pasted != nil || m.cleanup.pending {
		t.Fatal("pasted text confirmed removal")
	}

	x, y = find(t, m, "r Remove worktree")
	m = click(m, x, y)
	if !m.cleanup.pending {
		t.Fatal("clicking cleanup confirmation did not request removal")
	}

	next, _ = m.Update(cleanupResultMessage{
		review: m.cleanup,
		result: core.CleanupResult{Path: worktree, Branch: "writing"},
	})
	m = next.(model)
	find(t, m, "Worktree removed")
	m = shortcut(m, tea.KeyEsc)
	if m.cleanup != nil || !m.archive.reading || m.archive.offset != 2 || m.canCleanArchivedWorktree() {
		t.Fatal("cleanup did not return to the archived transcript at its previous position")
	}
}
