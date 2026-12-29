package tui

import (
	"context"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const loadingConversation = "Loading conversation…"

type liveRefresh struct {
	tick    uint64
	cancel  context.CancelFunc
	pending bool
}

type refreshTarget struct {
	session string
	client  *local.Client
	worker  string
}

func (m model) refreshTarget() refreshTarget {
	target := refreshTarget{session: m.current, client: m.client}
	if m.hasSelectedWorker() {
		target.worker = m.data.Workers[m.selected].ID
	}
	return target
}

func (m model) conversationLoading() bool {
	return m.hasSelectedWorker() && m.liveView != nil && !m.liveView.HasConversation(m.data.Workers[m.selected].ID)
}

func (m model) actionNeedsConversation(action string) bool {
	switch action {
	case "copy-reply", "dismiss-finding", "fold", "group-prev", "group-next", "toggle-group", "test-source", "changes",
		"history-prompt", "history-timeline", "history-reasoning", "history-reply":
		return true
	case "pgup", "pgdown":
		return m.changes == nil && !m.detailOpen()
	default:
		return false
	}
}

// startRefresh invalidates the waiting poll. If a request is already in
// flight, its answer starts the refresh for the new selection.
func (m *model) startRefresh() tea.Cmd {
	m.liveRefresh.tick++
	if m.liveRefresh.cancel != nil {
		m.liveRefresh.pending = true
		m.liveRefresh.cancel()
		return nil
	}
	target := m.refreshTarget()
	if target.client == nil {
		return nil
	}

	parent, cancel := context.WithCancel(m.ctx)
	m.liveRefresh.cancel = cancel
	var previous local.SnapshotView
	if m.liveView != nil {
		previous = *m.liveView
	}
	outputs := m.openToolOutputs()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		defer cancel()
		view, changed, err := target.client.RefreshSnapshot(ctx, previous, target.worker, outputs)
		return snapshotMessage{sessionID: target.session, client: target.client, view: &view, data: view.Data, unchanged: !changed, err: err}
	}
}

func (m *model) scheduleRefresh() tea.Cmd {
	m.liveRefresh.tick++
	tick := m.liveRefresh.tick
	return tea.Tick(refreshInterval, func(time.Time) tea.Msg { return refreshMessage{tick: tick} })
}

func (m model) openToolOutputs() []core.TUIToolKey {
	if len(m.expandedGroups) == 0 || !m.hasSelectedWorker() || m.archive != nil {
		return nil
	}
	worker := m.data.Workers[m.selected]
	var keys []core.TUIToolKey
	for _, id := range worker.RequestIDs {
		request, ok := m.historyRequest(worker.ID, id)
		if !ok || m.historySections[m.historyKey(worker.ID, id, historyTimeline)] == historyFolded {
			continue
		}
		if m.hasSummary(id, request) && !m.expandedGroups[summaryKey(worker.ID, id)] {
			continue
		}
		for _, group := range request.ToolGroups {
			if m.expandedGroups[groupKey(worker.ID, id, group)] {
				keys = append(keys, group.TUIKey(id))
			}
		}
	}
	return keys
}

func (m model) updateLiveSnapshot(msg snapshotMessage) (tea.Model, tea.Cmd) {
	current := msg.sessionID != "" && msg.sessionID == m.current && msg.client == m.client
	openOldest := current && m.openOldest
	if current {
		m.openOldest = false
	}
	if m.liveRefresh.cancel != nil {
		m.liveRefresh.cancel()
		m.liveRefresh.cancel = nil
	}
	if m.liveRefresh.pending {
		m.liveRefresh.pending = false
		refresh := m.startRefresh()
		m.unchangedUI = true
		return m, refresh
	}
	next := m.scheduleRefresh()
	if !current {
		m.unchangedUI = true
		return m, next
	}
	hadError := m.err != nil
	m.err = msg.err
	wasEmpty := m.sessionEmpty
	m.sessionEmpty = msg.err == nil && msg.view != nil && msg.view.NoLiveWorkers
	if msg.err != nil {
		m.clearConversationChecks()
		return m, next
	}
	if m.sessionEmpty && !wasEmpty {
		m.setupOffset = 0
	}
	if msg.unchanged {
		rescoped := m.refreshScope()
		opened := openOldest && m.openOldestApproval()
		m.unchangedUI = !hadError && wasEmpty == m.sessionEmpty && !rescoped && !opened
		return m, tea.Batch(m.refreshChangeCounts(), next)
	}
	if msg.view != nil && msg.view.Reset {
		m.clearConversationChecks()
	}
	m.liveView = msg.view
	m.noticeClosedWorkers(m.data.Workers, msg.data)
	m.applySnapshot(msg.data)
	if openOldest {
		m.openOldestApproval()
	}
	return m, tea.Batch(m.refreshChangeCounts(), next)
}

// A ready worker can cross the scope's idle cutoff without a service change.
func (m *model) refreshScope() bool {
	if !m.scopeActive() || m.liveView == nil {
		return false
	}
	raw := m.liveView.Data
	scoped, hidden := m.scopeSnapshot(raw)
	if hidden == m.hidden && slices.EqualFunc(scoped.Workers, m.data.Workers, func(a, b core.Worker) bool { return a.ID == b.ID }) {
		return false
	}
	m.applySnapshot(raw)
	return true
}

type terminalFrame struct {
	second int64
	text   string
}

// Bubble Tea draws a view for every message, including the refresh timer
// and its unchanged answer. Reuse that frame within the display clock's
// current second so those messages do not lay out the conversation again.
func (m model) View() string {
	if m.frame == nil {
		return m.renderFrame()
	}
	second := m.now().Unix()
	if m.unchangedUI && m.discovered && m.frame.second == second {
		return m.frame.text
	}
	text := m.renderFrame()
	*m.frame = terminalFrame{second: second, text: text}
	return text
}
