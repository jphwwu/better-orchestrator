package tui

import (
	"context"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// refresh captures the selection on the update loop before the command runs.
func (m model) refresh() tea.Cmd {
	client, parent, session := m.client, m.ctx, m.current
	if client == nil {
		return func() tea.Msg { return snapshotMessage{} }
	}
	var previous local.SnapshotView
	if m.liveView != nil {
		previous = *m.liveView
	}
	var worker string
	if m.hasSelectedWorker() {
		worker = m.data.Workers[m.selected].ID
	}
	outputs := m.openToolOutputs()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		defer cancel()
		view, changed, err := client.RefreshSnapshot(ctx, previous, worker, outputs)
		return snapshotMessage{sessionID: session, client: client, view: &view, data: view.Data, unchanged: !changed, err: err}
	}
}

func (m model) openToolOutputs() []core.TUIToolKey {
	if len(m.expandedGroups) == 0 || !m.hasSelectedWorker() || m.archive != nil {
		return nil
	}
	worker := m.data.Workers[m.selected]
	var keys []core.TUIToolKey
	for _, id := range worker.RequestIDs {
		request := m.data.Requests[id]
		if m.hasSummary(id, request) && !m.expandedGroups[summaryKey(worker.ID, id)] {
			continue
		}
		for _, group := range request.ToolGroups {
			if m.expandedGroups[groupKey(worker.ID, group)] {
				keys = append(keys, core.TUIToolKey{TurnID: group.TurnID, ItemID: group.ItemID})
			}
		}
	}
	return keys
}

func (m model) updateLiveSnapshot(msg snapshotMessage) (tea.Model, tea.Cmd) {
	next := tea.Tick(refreshInterval, func(time.Time) tea.Msg { return refreshMessage{} })
	if msg.sessionID != m.current || msg.sessionID == "" || msg.client != m.client {
		m.unchangedUI = true
		return m, next
	}
	hadError := m.err != nil
	openOldest := m.openOldest
	m.openOldest = false
	m.err = msg.err
	if msg.err != nil {
		return m, next
	}
	if msg.unchanged {
		rescoped := m.refreshScope()
		opened := openOldest && m.openOldestApproval()
		m.unchangedUI = !hadError && !rescoped && !opened
		return m, tea.Batch(m.refreshChangeCounts(), next)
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
