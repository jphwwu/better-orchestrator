package tui

import (
	"context"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

const cleanupRequestTimeout = 12 * time.Second

type cleanupClient interface {
	PreviewCleanup(context.Context, string) (core.CleanupPreview, error)
	RemoveWorktree(context.Context, string, string) (core.CleanupResult, error)
}

type cleanupReview struct {
	client   cleanupClient
	workerID string
	preview  core.CleanupPreview
	result   core.CleanupResult
	err      error
	offset   int
	pending  bool
}

type cleanupPreviewMessage struct {
	review  *cleanupReview
	preview core.CleanupPreview
	err     error
}

type cleanupResultMessage struct {
	review *cleanupReview
	result core.CleanupResult
	err    error
}

func (m *model) openCleanup() tea.Cmd {
	if len(m.data.Workers) == 0 {
		return nil
	}

	return m.reviewCleanup(m.client, m.data.Workers[m.selected].ID)
}

func (m *model) reviewCleanup(client cleanupClient, workerID string) tea.Cmd {
	review := &cleanupReview{client: client, workerID: workerID, pending: true}
	m.cleanup = review
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, cleanupRequestTimeout)
		defer cancel()

		preview, err := client.PreviewCleanup(ctx, workerID)
		return cleanupPreviewMessage{review: review, preview: preview, err: err}
	}
}

func (m model) cleanupKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.updateCleanup("quit")
	case "esc":
		return m.updateCleanup("esc")
	case "ctrl+u", "pgup", "up":
		return m.updateCleanup("pgup")
	case "ctrl+d", "pgdown", "down":
		return m.updateCleanup("pgdown")
	case "r":
		if !msg.Paste {
			return m.updateCleanup("remove")
		}
	}

	return m, nil
}

func (m model) updateCleanup(action string) (tea.Model, tea.Cmd) {
	review := m.cleanup
	switch action {
	case "quit":
		return m, tea.Quit
	case "esc":
		if !review.pending || review.preview.Token == "" {
			m.cleanup = nil
		}
	case "pgup":
		review.offset = max(0, review.offset-m.reviewHeight())
	case "pgdown":
		maxStart := max(0, len(m.cleanupLines())-m.reviewHeight())
		review.offset = min(maxStart, review.offset+m.reviewHeight())
	case "remove":
		if !m.canRemove(len(m.cleanupLines())) {
			return m, nil
		}

		review.pending = true
		token := review.preview.Token
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(m.ctx, cleanupRequestTimeout)
			defer cancel()

			result, err := review.client.RemoveWorktree(ctx, review.workerID, token)
			return cleanupResultMessage{review: review, result: result, err: err}
		}
	}

	return m, nil
}

func (m *model) finishCleanup(msg cleanupResultMessage) {
	if m.cleanup != msg.review {
		return
	}

	m.cleanup.result, m.cleanup.err, m.cleanup.pending = msg.result, msg.err, false
	m.cleanup.offset = 0
	if msg.err != nil || m.archive == nil || !m.archive.reading {
		return
	}

	worker := &m.archive.workers[m.archive.selected].Worker
	if worker.ID == msg.review.workerID {
		worker.WorktreeRemoved = true
	}
}

func (m model) canRemove(lines int) bool {
	review := m.cleanup
	return !review.pending && review.err == nil && review.result.Path == "" && review.preview.Token != "" &&
		m.height >= 6 && m.width >= 18 && review.offset+m.reviewHeight() >= lines
}

func (m model) cleanupLines() []string {
	review := m.cleanup
	preview := review.preview
	quote := strconv.QuoteToGraphic
	lines := []string{"Worker " + review.workerID}
	switch {
	case review.result.Path != "":
		lines = append(lines, "Worktree removed", "Path "+quote(review.result.Path), "Branch retained "+quote(review.result.Branch))
		if review.result.Warning != "" {
			lines = append(lines, clean(review.result.Warning))
		}
	case review.err != nil:
		lines = append(lines, clean(review.err.Error()))
	case preview.Path != "":
		lines = append(lines, "Path "+quote(preview.Path), "Branch "+quote(preview.Branch))
		// With no listed changes or commits, a blocked review may have
		// found local work only through the raw content check.
		if preview.Head != "" && (preview.Blocked == "" || len(preview.Changes) > 0 || len(preview.Unmerged) > 0) {
			lines = appendCleanupEntries(lines, "Uncommitted changes", preview.Changes)
		}
		if preview.Base != "" {
			lines = append(lines, "Merge target "+preview.Base)
			lines = appendCleanupEntries(lines, "Unmerged commits", preview.Unmerged)
		}
		if preview.Blocked != "" {
			lines = append(lines, clean(preview.Blocked))
		}
		if preview.Pending != "" {
			lines = append(lines, clean(preview.Pending))
		}
	default:
		lines = append(lines, "Inspecting Git checkout…")
	}

	return strings.Split(ansi.Hardwrap(strings.Join(lines, "\n"), m.reviewWidth(), true), "\n")
}

func appendCleanupEntries(lines []string, label string, entries []string) []string {
	if len(entries) == 0 {
		return append(lines, label+": none")
	}

	lines = append(lines, label)
	for _, entry := range entries {
		lines = append(lines, strconv.QuoteToGraphic(entry))
	}
	return lines
}
