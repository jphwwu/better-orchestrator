package tui

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// The conversation view spans the visible services. An explicit session
// opens the single-tab list, where Tab still changes the active service.
func (m model) combinedConversations() bool {
	// The offline tour has a scripted selection order within each tab.
	if m.demo != nil || m.requested != "" || m.workerGrouping() != local.GroupByConversation || m.inboxShown() || m.archive != nil {
		return false
	}
	if m.listProjection {
		return true
	}
	// A remaining private tab must keep its folded header when the other
	// services close. Otherwise its hidden workers would become actionable.
	if m.foldedSections[workerSectionKey{sessionID: m.current, mode: local.GroupByConversation}] {
		if tab, ok := m.currentTab(); ok && !tab.info.Shared && len(m.data.Workers) > 0 {
			return true
		}
	}
	for _, tab := range m.sessions {
		if tab.info.ID != m.current && (len(tab.data.Workers) > 0 || len(tab.subagents) > 0) {
			return true
		}
	}
	return false
}

// listModel is a read-only projection for the existing per-tab grouping and
// card renderers. Only the active service has a live selection and details.
func (m model) listModel(tab sessionTab) model {
	if tab.info.ID != m.current {
		m.listProjection = true
		m.current, m.data, m.client, m.liveView = tab.info.ID, tab.data, tab.client, tab.view
		m.changeCounts, m.readResults = nil, m.tabSelections[m.current].read
	}
	return m
}

func (m model) conversationItems() []workerListItem {
	var items []workerListItem
	if m.combinedConversations() {
		for _, tab := range m.sessions {
			list := m.listModel(tab)
			sections := list.workerSections()
			if tab.info.ID == m.current && m.err != nil {
				for i := range sections {
					sections[i].source = "offline"
				}
			} else if tab.info.ID != m.current && tab.view != nil && tab.view.Legacy() {
				for i := range sections {
					sections[i].cached = true
				}
			}
			items = append(items, list.listItems(sections, nil, nil)...)
		}
	} else {
		items = m.listItems(m.workerSections(), nil, nil)
	}

	// The same project title, or the same visible prefix of a long title,
	// can belong to unrelated conversations. Number collisions by full
	// identity, independently of selection, order or how many are folded.
	groups := make(map[string][]*workerSection)
	for _, item := range items {
		if item.selection.kind == sectionRow {
			section := item.section
			prefix := ansi.Truncate(oneLine(section.label), 10, "")
			groups[prefix] = append(groups[prefix], section)
		}
	}
	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		slices.SortFunc(group, func(a, b *workerSection) int {
			return cmp.Or(strings.Compare(a.key.sessionID, b.key.sessionID), strings.Compare(a.key.value, b.key.value))
		})
		for i, section := range group {
			section.number = strconv.Itoa(i + 1)
		}
	}
	return items
}

func sourceLabel(source string) string {
	switch source {
	case "claude-session":
		return "Claude"
	case "codex-thread":
		return "Codex"
	}
	return ""
}

func (m model) nameConversation(section *workerSection) {
	tab, _ := m.currentTab()
	if !tab.info.Shared && m.combinedConversations() {
		section.label = cmp.Or(tab.info.Label, m.current)
		section.source = cmp.Or(sourceLabel(tab.info.IDSource), ansi.Truncate(oneLine(tab.info.Client), 10, "…"), "Private")
		return
	}
	section.label = m.conversationLabel(*section)
	if section.key.value == "" {
		return
	}
	for _, entry := range section.workers {
		if source := sourceLabel(m.data.Workers[entry.index].OwnerSource); source != "" {
			section.source = source
			return
		}
	}
	if m.combinedConversations() {
		section.source = "Shared"
	}
}

func (section workerSection) conversationHeading(width int) string {
	label, source := section.label, section.source
	if section.cached {
		source += " (cached)"
	}
	if section.number != "" {
		source += " #" + section.number
	}
	if source == "" {
		return conversationLabel(section.key.value, label, width)
	}
	source = strings.TrimSpace(source)
	// Preserve the hash at the end of automatically named Codex chats.
	id := cmp.Or(section.key.value, section.key.sessionID)
	if section.source == "Codex" && len(id) >= 8 && strings.HasPrefix(label, "Codex · ") && strings.HasSuffix(label, " · "+id[:8]) {
		extra := strings.TrimPrefix(source, "Codex")
		if room := width - lipgloss.Width(extra); room >= 8 {
			return conversationLabel(id, label, room) + extra
		}
	}
	suffix := " · " + source
	room := width - lipgloss.Width(suffix)
	if room < 2 {
		return ansi.Truncate(source, width, "…")
	}
	return ansi.Truncate(oneLine(label), room, "…") + suffix
}

// Resolve the full session and service again before using a list item. The
// active client, history and action dialogs move together in switchSession.
func (m *model) activateListItem(item workerListItem) bool {
	row := item.selection
	for _, tab := range m.sessions {
		if tab.info.ID == row.sessionID && tab.identity() == item.service {
			list := m.listModel(tab)
			if row.kind == workerRow && list.firstWorkerOf([]string{row.id}) < 0 {
				return false
			}
			if row.kind == subagentRow && !slices.ContainsFunc(tab.subagents, func(agent local.ClaudeSubagent) bool {
				return agent.ID == row.id && agent.ConversationID == row.conversationID
			}) {
				return false
			}
			m.switchSession(row.sessionID)
			return true
		}
	}
	return len(m.sessions) == 0 && row.sessionID == m.current
}

// linkedConversation returns a section only for a verified hook session.
// A shared worker without an owner must never absorb an unidentified agent.
func (m model) linkedConversation(agent local.ClaudeSubagent) (workerSectionKey, bool) {
	if m.inboxShown() || m.workerGrouping() != local.GroupByConversation || !m.showsSectionHeaders() || agent.ConversationID == "" {
		return workerSectionKey{}, false
	}
	tab, _ := m.currentTab()
	key := workerSectionKey{sessionID: m.current, mode: local.GroupByConversation}
	if tab.info.Shared {
		key.value = agent.ConversationID
	} else if agent.ConversationID != m.current {
		return workerSectionKey{}, false
	}
	return key, true
}

// A disappearing service may come back with the same session and worker
// IDs. Its old selection, confirmations and folds cannot follow it there.
func (m *model) forgetDeparted(tabs []sessionTab, ended map[serviceIdentity]bool) {
	oldTabs := m.allTabs
	if oldTabs == nil && m.client != nil {
		oldTabs = m.sessions
	}
	for _, old := range oldTabs {
		if slices.ContainsFunc(tabs, func(tab sessionTab) bool { return tab.identity() == old.identity() }) {
			continue
		}
		id := old.info.ID
		if id == m.current {
			m.switchSession("")
			m.selectionLost = true
		}
		delete(m.tabSelections, id)
		for visit := range m.attentionVisited {
			if visit.sessionID == id {
				delete(m.attentionVisited, visit)
			}
		}
		for key := range m.foldedSections {
			if key.sessionID == id {
				delete(m.foldedSections, key)
			}
		}
		for key := range m.questionDrafts {
			if key.sessionID == id {
				delete(m.questionDrafts, key)
			}
		}
	}

	// The unfiltered inventory can prove replacement. An omitted or
	// unresponsive tab, including a hook-only stand-in, leaves drafts parked.
	for _, tab := range tabs {
		if saved, ok := m.otherMessages[tab.info.ID]; ok && tab.socket != (local.SocketIdentity{}) &&
			saved.service.stateDir == tab.info.StateDir && saved.service.socket != tab.socket {
			delete(m.otherMessages, tab.info.ID)
		}
	}
	for service := range ended {
		if m.otherMessages[service.sessionID].service == service {
			delete(m.otherMessages, service.sessionID)
		}
	}
}

func (m model) currentService() serviceIdentity {
	tab, _ := m.currentTab()
	return tab.identity()
}

// Older services ignore the view parameter and send every conversation.
// Compare the small worker list first so inactive legacy tabs can discover
// new workers and pending decisions without polling every conversation.
func (m model) discoveryView(ctx context.Context, tab sessionTab, previous local.SnapshotView) (local.SnapshotView, error) {
	if previous.Legacy() {
		if tab.identity() == m.currentService() && m.liveView != nil && m.err == nil {
			return *m.liveView, nil
		}
		list, err := tab.client.List(ctx, true)
		if err != nil {
			return local.SnapshotView{}, err
		}
		if !legacySelectionChanged(previous.Data, list.Workers) {
			return previous, nil
		}
	}
	view, _, err := tab.client.RefreshSnapshot(ctx, previous, "", nil)
	return view, err
}

func legacySelectionChanged(previous core.Snapshot, workers []core.Worker) bool {
	if len(previous.Workers) != len(workers) {
		return true
	}
	for i, w := range workers {
		old := previous.Workers[i]
		if old.ID != w.ID || old.Status != w.Status || old.Name != w.Name ||
			old.OwnerLabel != w.OwnerLabel || old.LatestRequestID != w.LatestRequestID ||
			!slices.Equal(old.RequestIDs, w.RequestIDs) {
			return true
		}
	}
	return false
}
