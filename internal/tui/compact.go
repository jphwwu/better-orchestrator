package tui

import (
	"cmp"
	"slices"
	"strings"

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

func (m model) compactListHeight() int {
	rows := 2 // title and list controls
	items := m.workerListItems()
	for i, item := range items {
		switch item.selection.kind {
		case sectionRow:
			rows++
		case workerRow:
			rows += workerEntryRows
		case subagentRow:
			rows += nativeEntryRows
			if m.startsConversation(items, i) {
				rows++
			}
		}
	}
	return rows
}

// Number equal names in session and worker ID order so scrolling and
// changing the selection leave the same number next to each worker.
func (m model) compactWorkerNumbers() map[workerListSelection]int {
	groups := make(map[string][]workerListSelection)
	add := func(list model) {
		for _, worker := range list.data.Workers {
			name := list.workerRowName(worker)
			groups[name] = append(groups[name], workerListSelection{kind: workerRow, sessionID: list.current, id: worker.ID})
		}
	}
	add(m)
	if m.combinedConversations() {
		for _, tab := range m.sessions {
			if tab.info.ID != m.current {
				add(m.listModel(tab))
			}
		}
	}

	numbers := make(map[workerListSelection]int)
	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		slices.SortFunc(group, func(a, b workerListSelection) int {
			return cmp.Or(strings.Compare(a.sessionID, b.sessionID), strings.Compare(a.id, b.id))
		})
		for i, selection := range group {
			numbers[selection] = i + 1
		}
	}
	return numbers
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
			if request, ok := m.historyRequest(worker.ID, id); ok &&
				(request.Status == "working" || request.Status == "canceling") {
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
	if request, ok := m.historyRequest(worker.ID, id); ok {
		return request
	}
	return core.Request{}
}
