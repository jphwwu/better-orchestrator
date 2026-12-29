package tui

import (
	stdmaps "maps"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

type liveHistoryKey struct {
	snapshot      *local.SnapshotView
	session       string
	worker        string
	width         int
	theme         int
	raw           bool
	compact       bool
	height        int
	focusedResult string
	checkDiffers  bool
	focus         toolGroupKey
	timeline      historySectionKey
}

type liveHistoryCache struct {
	key      liveHistoryKey
	expanded map[toolGroupKey]bool
	refuted  map[string]bool
	read     map[string]bool
	sections map[historySectionKey]historySectionMode
	lines    historyView
}

// History includes off-screen lines for scrolling and click targets. Keep it
// across frames that only need to update the surrounding clocks and status.
func (m model) historyLines(width int) historyView {
	cache := m.historyCache
	if cache == nil || m.liveView == nil || m.archive != nil || !m.hasSelectedWorker() {
		return m.renderHistory(width)
	}

	selected := m.data.Workers[m.selected]
	worker := selected.ID
	key := liveHistoryKey{
		snapshot: m.liveView, session: m.current, worker: worker, width: width, theme: themeIndex(m.theme().id),
		raw: m.rawConversations[worker], focus: m.focusedGroups[worker], checkDiffers: m.conversationCheckDiffers(selected),
		compact: m.compactConversation(), focusedResult: m.focusedResult, timeline: m.readingTimeline(worker),
	}
	key.height = m.historyHeight()
	if cache.key == key && stdmaps.Equal(cache.expanded, m.expandedGroups) &&
		stdmaps.Equal(cache.refuted, m.expandedRefuted) && stdmaps.Equal(cache.read, m.readResults) &&
		stdmaps.Equal(cache.sections, m.historySections) {
		return cache.lines
	}
	lines := m.renderHistory(width)
	*cache = liveHistoryCache{
		key: key, expanded: stdmaps.Clone(m.expandedGroups), refuted: stdmaps.Clone(m.expandedRefuted),
		read: stdmaps.Clone(m.readResults), sections: stdmaps.Clone(m.historySections), lines: lines,
	}
	return lines
}
