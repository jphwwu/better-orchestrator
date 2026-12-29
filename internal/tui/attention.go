package tui

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const noAttentionNotice = "No items need attention"

type attentionKind int

const (
	approvalAttention attentionKind = iota
	questionAttention
	failureAttention
	replyAttention
	// stalledAttention is a working request whose model provider stays
	// silent past the stall limit; only the Inbox shows it as a card.
	stalledAttention
)

type attentionItem struct {
	kind      attentionKind
	sessionID string
	workerID  string
	requestID string
	id        string
	arrived   time.Time
}

type attentionVisit struct {
	sessionID, id string
}

func (item attentionItem) visit() attentionVisit {
	return attentionVisit{item.sessionID, item.id}
}

func (i attentionItem) priority() int {
	if i.kind == approvalAttention || i.kind == questionAttention {
		return 0
	}
	return 1
}

type attentionCounts [5]int

func (counts attentionCounts) marker(kind attentionKind, glyph string) string {
	if counts[kind] == 0 {
		return ""
	}
	return " " + glyph + strconv.Itoa(counts[kind])
}

func (m model) sessionAttention(tab sessionTab) []attentionItem {
	data := tab.data
	if tab.info.ID == m.current {
		data = m.data
	}

	var items []attentionItem
	for _, worker := range data.Workers {
		items = append(items, m.workerAttention(tab.info.ID, data, worker)...)
	}

	return items
}

func (m model) workerAttention(sessionID string, data core.Snapshot, worker core.Worker) []attentionItem {
	read := m.readResults
	if sessionID != m.current {
		read = m.tabSelections[sessionID].read
	}
	return attentionItems(sessionID, data, worker, read)
}

// attentionItems is what a worker needs the user for: its pending approvals
// and worker questions, and the results nobody has read. readResults holds the
// results this TUI marked read itself; a consumer outside the TUI passes nil.
func attentionItems(sessionID string, data core.Snapshot, worker core.Worker, readResults map[string]bool) []attentionItem {
	var items []attentionItem
	for _, id := range worker.RequestIDs {
		request := data.Requests[id]
		item := attentionItem{sessionID: sessionID, workerID: worker.ID, requestID: id}
		for _, approval := range request.Approvals {
			if approval.State == "pending" {
				item.kind, item.id, item.arrived = approvalAttention, approval.ID, approval.RequestedAt
				items = append(items, item)
			}
		}

		for _, question := range request.Questions {
			if question.State == "pending" {
				item.kind, item.id, item.arrived = questionAttention, question.ID, question.RequestedAt
				items = append(items, item)
			}
		}

		if request.HasResult() && !request.ResultRead && !readResults[id] {
			item.kind, item.id, item.arrived = replyAttention, id, request.FinishedAt
			if request.Status == "failed" {
				item.kind = failureAttention
			}
			if item.arrived.IsZero() {
				item.arrived = request.StartedAt
			}
			items = append(items, item)
		}
	}

	return items
}

func countAttention(items []attentionItem) attentionCounts {
	var counts attentionCounts
	for _, item := range items {
		counts[item.kind]++
	}

	return counts
}

func (m *model) jumpToAttention() tea.Cmd {
	if (m.review != nil && m.review.submitting) || (m.question != nil && m.question.submitting) {
		return nil
	}

	var items []attentionItem
	for _, tab := range m.sessions {
		items = append(items, m.sessionAttention(tab)...)
	}

	if len(items) == 0 {
		m.attentionNotice = noAttentionNotice
		m.attentionVisited = nil
		return nil
	}

	slices.SortFunc(items, func(a, b attentionItem) int {
		if order := cmp.Compare(a.priority(), b.priority()); order != 0 {
			return order
		}
		if order := a.arrived.Compare(b.arrived); order != 0 {
			return order
		}
		return cmp.Compare(a.id, b.id)
	})

	// Retain visits only while the item stays open. Once everything open
	// has had a turn, start again with the oldest blocking item.
	notVisited := slices.IndexFunc(items, func(item attentionItem) bool {
		return !m.attentionVisited[item.visit()]
	})
	if notVisited < 0 {
		m.attentionVisited = nil
		notVisited = 0
	}

	next := items[notVisited]
	visited := make(map[attentionVisit]bool)
	for _, item := range items {
		if m.attentionVisited[item.visit()] {
			visited[item.visit()] = true
		}
	}
	visited[next.visit()] = true
	m.attentionVisited = visited

	m.preserveQuestionDraft()
	m.switchSession(next.sessionID)
	m.clearDecisionInspection()
	m.review, m.question, m.changes = nil, nil, nil
	m.decisionOrigin = nil
	index := slices.IndexFunc(m.data.Workers, func(w core.Worker) bool { return w.ID == next.workerID })
	if index < 0 {
		return nil
	}

	m.selectWorker(index)
	request := m.data.Requests[next.requestID]
	switch next.kind {
	case approvalAttention:
		for _, approval := range request.Approvals {
			if approval.ID == next.id {
				m.openApproval(index, next.requestID, approval)
				break
			}
		}
	case questionAttention:
		m.openQuestion(next.requestID, next.id)
	case failureAttention, replyAttention:
		if m.compactShown() {
			m.compact = false
		}
		return m.openResult(next.requestID)
	}

	return nil
}

// reconcileAttentionNotice removes notices whose conditions no longer hold
// in the data the next frame and the F3 action use.
func (m *model) reconcileAttentionNotice() {
	switch m.attentionNotice {
	case "":
		if m.retryNotice.requestID == "" {
			return // The retry command is still waiting for its receipt.
		}
	case noAttentionNotice:
		for _, tab := range m.sessions {
			if len(m.sessionAttention(tab)) > 0 {
				m.attentionNotice = ""
				break
			}
		}
	case retryingNotice:
		if !m.retryNoticeFinished() {
			return
		}
		m.attentionNotice = ""
	}
	m.retryNotice = retryTarget{}
}

type resultReadMessage struct {
	service   serviceIdentity
	requestID string
	err       error
}

func (m *model) openResult(requestID string) tea.Cmd {
	request := m.data.Requests[requestID]
	if !request.HasResult() {
		return nil
	}

	m.focusedResult = requestID
	if request.ResultRead || m.readResults[requestID] || m.readingResults[requestID] {
		return nil
	}

	client, baseCtx := m.client, m.ctx
	service := m.currentService()
	if client == nil {
		m.rememberReadResult(requestID)
		return nil
	}
	if m.readingResults == nil {
		m.readingResults = make(map[string]bool)
	}
	m.readingResults[requestID] = true

	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
		defer cancel()
		return resultReadMessage{service: service, requestID: requestID, err: client.MarkResultRead(ctx, requestID)}
	}
}

func (m *model) rememberReadResult(requestID string) {
	if m.readResults == nil {
		m.readResults = make(map[string]bool)
	}
	m.readResults[requestID] = true
	if m.workerGrouping() == local.GroupByState && m.hasSelectedWorker() {
		delete(m.foldedSections, m.sectionKey(m.selected))
	}
}
