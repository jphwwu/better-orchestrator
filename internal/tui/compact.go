package tui

import (
	"slices"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func (m model) compactShown() bool {
	return m.compact && !m.inboxOpen && m.changes == nil
}

func (m model) compactButton() button {
	label := "compact"
	if m.compact {
		label = "chat"
	}
	return button{key: m.keys.alt("V"), label: label, action: "toggle-compact"}
}

func (m model) compactTaskPreview(area rect) []string {
	s := m.theme()
	worker := m.data.Workers[m.selected]
	text := "Task unavailable"
	if m.conversationLoading() {
		text = loadingConversation
	} else if task := oneLine(m.compactPreviewRequest(worker).Task); task != "" {
		text = task
	}

	line := s.muted.Render(ansi.Truncate(text, max(1, area.w-4), "…"))
	return s.box("Task preview · "+oneLine(worker.DisplayName()), []string{line}, area.w, area.h, false)
}

func (m model) compactPreviewRequest(worker core.Worker) core.Request {
	if row := worker.ListActivity; row != nil && row.RequestID != "" {
		if request, ok := m.historyRequest(worker.ID, row.RequestID); ok {
			return request
		}
		return core.Request{}
	}
	switch worker.Status {
	case "working", "awaiting approval", "awaiting answer", "canceling":
		// The latest request can be a follow-up queued behind the active one.
		for _, id := range slices.Backward(worker.RequestIDs) {
			request := m.data.Requests[id]
			if request.Status == "working" || request.Status == "canceling" {
				return request
			}
		}
	}
	for _, id := range worker.RequestIDs {
		if request, ok := m.historyRequest(worker.ID, id); ok && request.Status == "queued" {
			return request
		}
	}

	id := worker.LatestRequestID
	if id == "" && len(worker.RequestIDs) > 0 {
		id = worker.RequestIDs[len(worker.RequestIDs)-1]
	}
	return m.data.Requests[id]
}
