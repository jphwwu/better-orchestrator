package tui

type historyAnchor struct {
	target   lineTarget
	line     int
	row      int
	timeline historySectionKey
}

// Keep the visible item and its relative line when a streamed reply grows
// or a provider delivers an earlier item late. The offset is still the fallback
// when that item was removed and no section containing it remains.
func (m *model) rememberHistoryPosition(lines historyView, start, index int) {
	height := m.historyHeight()
	m.offset = max(0, len(lines.text)-height-start)
	m.historyAnchor = historyAnchor{}
	for index >= 0 && index < min(start+height, len(lines.targets)) && lines.targets[index].section.request == "" {
		index++
	}
	if index < 0 || index >= len(lines.targets) || lines.targets[index].section.request == "" {
		return
	}
	target := historyAnchorTarget(lines.targets[index])
	line := 0
	for i := index - 1; i >= 0 && historyAnchorTarget(lines.targets[i]) == target; i-- {
		line++
	}
	m.historyAnchor = historyAnchor{target: target, line: line, row: index - start}
	// The first visible line can be the prompt. Remember the most recent
	// visible step as well, so a new step cannot turn it into a preview.
	for i := min(start+height, len(lines.targets)) - 1; i >= start; i-- {
		entry := lines.targets[i]
		if entry.section.section == historyTimeline && !entry.preview && entry.group != (toolGroupKey{}) {
			m.historyAnchor.timeline = entry.section
			break
		}
	}
}

// A new step can make the default timeline switch to its two latest entries.
// Keep the full timeline while its earlier entries are being read.
func (m model) readingTimeline(workerID string) historySectionKey {
	key := m.historyAnchor.timeline
	if m.offset > 0 && key.section == historyTimeline &&
		key == m.historyKey(workerID, key.request, historyTimeline) {
		return key
	}
	return historySectionKey{}
}

func historyAnchorTarget(target lineTarget) lineTarget {
	target.preview = false
	target.resultID = ""
	return target
}

func (anchor historyAnchor) start(lines historyView, selected historySectionKey) int {
	key := anchor.target.section
	if key.request == "" || key.worker != selected.worker || key.session != selected.session {
		return -1
	}
	remaining := anchor.line
	last := -1
	for i, target := range lines.targets {
		if historyAnchorTarget(target) != anchor.target {
			continue
		}
		last = i
		if remaining == 0 {
			break
		}
		remaining--
	}
	if last < 0 {
		last = lines.sectionIndex(key)
	}
	if last < 0 {
		return -1
	}
	return max(0, last-anchor.row)
}

func (m *model) keepHistoryLine(lines historyView, index, row int) {
	if index < 0 {
		return
	}
	start := min(max(index-row, 0), max(0, len(lines.text)-m.historyHeight()))
	m.rememberHistoryPosition(lines, start, index)
}
