package tui

// workerDetail is the view behind the conversation header. It shows the
// numbers the one-line header leaves out, in the place of the conversation,
// until the user leaves it.
type workerDetail struct {
	workerID string
	offset   int
}

// detailOpen reports whether the detail view of the selected worker is open.
func (m model) detailOpen() bool {
	return m.detail != nil && m.hasSelectedWorker() && m.data.Workers[m.selected].ID == m.detail.workerID
}

func (m *model) toggleDetail() {
	if m.detailOpen() {
		m.detail = nil
		return
	}
	if !m.hasSelectedWorker() {
		return
	}

	m.detail = &workerDetail{workerID: m.data.Workers[m.selected].ID}
	m.changes = nil
}

// detailBody is the part of the detail lines the conversation area shows.
func (m model) detailBody(width, height int) []string {
	s := m.theme()

	lines := []string{s.muted.Render(m.keys.ctrl("E") + " or Esc returns to the conversation")}
	lines = append(lines, m.workerDetailLines(width)...)
	start := min(max(0, m.detail.offset), max(0, len(lines)-height))
	return lines[start:min(len(lines), start+height)]
}

func (m *model) scrollDetail(delta int) {
	area := m.historyArea()
	total := len(m.workerDetailLines(area.w)) + 1
	m.detail.offset = min(max(0, m.detail.offset+delta), max(0, total-area.h))
}
