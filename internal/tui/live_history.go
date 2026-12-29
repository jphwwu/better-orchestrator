package tui

import (
	stdmaps "maps"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

type liveHistoryKey struct {
	snapshot     *local.SnapshotView
	worker       string
	width        int
	theme        int
	raw          bool
	checkDiffers bool
	focus        toolGroupKey
}

type liveHistoryCache struct {
	key      liveHistoryKey
	expanded map[toolGroupKey]bool
	refuted  map[string]bool
	read     map[string]bool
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
		snapshot: m.liveView, worker: worker, width: width, theme: themeIndex(m.theme().id),
		raw: m.rawConversations[worker], focus: m.focusedGroups[worker], checkDiffers: m.conversationCheckDiffers(selected),
	}
	if cache.key == key && stdmaps.Equal(cache.expanded, m.expandedGroups) &&
		stdmaps.Equal(cache.refuted, m.expandedRefuted) && stdmaps.Equal(cache.read, m.readResults) {
		return cache.lines
	}
	lines := m.renderHistory(width)
	*cache = liveHistoryCache{
		key: key, expanded: stdmaps.Clone(m.expandedGroups), refuted: stdmaps.Clone(m.expandedRefuted),
		read: stdmaps.Clone(m.readResults), lines: lines,
	}
	return lines
}
