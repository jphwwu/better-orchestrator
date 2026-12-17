package tui

import (
	"slices"

	"github.com/charmbracelet/lipgloss"
)

const (
	// maxTabLabel is the most a tab shows of a label, where the room allows.
	maxTabLabel = 24
	// baseTabLabel is what every tab gets first: its label up to six cells, so
	// that no tab is cut to a stump while another one takes the room.
	baseTabLabel = 6
	// tabPadding is the two cells of padding and the one of space around a tab.
	tabPadding = 3
)

// headerBrands are the brands from the full one to the shortest.
var headerBrands = []string{brand, " ◆ BO ", " ◆ "}

// tabSize is what one session tab asks of the header.
type tabSize struct {
	// natural is the label width the tab wants.
	natural int
	// markers is the width of the tab's markers, which never give way.
	markers int
}

// need is the room of a tab with a label of the given width.
func (t tabSize) need(label int) int { return label + t.markers + tabPadding }

// headerLayout is the brand and the placed tabs and buttons of the header.
type headerLayout struct {
	brand string
	tabs  []placed
}

func (m model) headerTabs() []placed {
	return m.headerLayout().tabs
}

// headerLayout places the header once: the sizes of the tabs decide the brand,
// and the brand decides the room of the tabs.
func (m model) headerLayout() headerLayout {
	s := m.theme()

	sizes, markers := m.tabSizes()
	fixed := m.fixedHeaderButtons(sizes)
	headerBrand := m.chooseBrand(sizes, fixed)
	offset := lipgloss.Width(headerBrand) + 1
	room := m.tabRoom(headerBrand, fixed)

	widths := allocateTabLabels(sizes, room)

	var buttons []button
	for index, tab := range m.sessions {
		style := s.tab
		if tab.info.ID == m.current {
			style = s.selectedTab
		}
		buttons = append(buttons, button{label: conversationLabel(tab.info.ID, tab.info.Label, widths[index]) + markers[index], action: "session:" + tab.info.ID, style: style})
	}

	buttons = append(buttons, fixed...)
	tabs := s.place(buttons, max(0, m.width-offset), true)
	for index := range tabs {
		tabs[index].x += offset
	}

	return headerLayout{brand: headerBrand, tabs: tabs}
}

// fixedHeaderButtons are the buttons that stay right of the session tabs of
// the given sizes. The quotas button gives way first: it is left out when,
// with it, the tabs would not get their base labels beside the shortest
// brand. Ctrl+A and the key help still open the Quotas view.
func (m model) fixedHeaderButtons(sizes []tabSize) []button {
	var fixed []button
	if m.scope != nil {
		fixed = append(fixed, button{key: "F12", label: m.scopeHeaderLabel(), action: "scope", compact: m.isNarrow()})
	}

	withQuotas := append(slices.Clone(fixed), m.inboxButton(), m.quotasButton(), m.archiveButton())
	need := 0
	for _, size := range sizes {
		need += size.need(min(size.natural, baseTabLabel))
	}
	if need <= m.tabRoom(headerBrands[len(headerBrands)-1], withQuotas) {
		return withQuotas
	}

	return append(fixed, m.inboxButton(), m.archiveButton())
}

// tabRoom is the room for the session tabs behind the given brand.
func (m model) tabRoom(headerBrand string, fixed []button) int {
	s := m.theme()

	room := m.width - lipgloss.Width(headerBrand) - 1
	for _, b := range fixed {
		room -= lipgloss.Width(s.renderButton(b)) + 1
	}

	return room
}

// tabSizes are the sizes of the session tabs and their markers.
func (m model) tabSizes() ([]tabSize, []string) {
	sizes := make([]tabSize, len(m.sessions))
	markers := make([]string, len(m.sessions))
	for index, tab := range m.sessions {
		counts := countAttention(m.sessionAttention(tab))
		needs, busy := m.sessionWorkerCounts(tab)
		markers[index] = workerCountMarker(stateNeedsYou, needs) + workerCountMarker(stateWorking, busy) +
			counts.marker(failureAttention, "✕") + counts.marker(replyAttention, "•")

		natural := min(maxTabLabel, lipgloss.Width(oneLine(tab.info.Label)))
		sizes[index] = tabSize{natural: natural, markers: lipgloss.Width(markers[index])}
	}

	return sizes, markers
}

// chooseBrand is the full brand while every tab fits whole beside it, else the
// first shorter one that does, else the shortest, which gives the tabs the
// most room.
func (m model) chooseBrand(sizes []tabSize, fixed []button) string {
	candidates := headerBrands
	if m.isNarrow() {
		candidates = headerBrands[1:]
	}

	for _, candidate := range candidates {
		total := 0
		for _, size := range sizes {
			total += size.need(size.natural)
		}
		if total <= m.tabRoom(candidate, fixed) {
			return candidate
		}
	}

	return candidates[len(candidates)-1]
}

// allocateTabLabels shares room between the session tabs and returns the label
// width of each. Every tab first gets its label up to baseTabLabel cells; when
// even that does not fit, the widest give up room one cell at a time down to
// one cell, so that every tab stays in the header with its markers. The room
// left goes to the tabs with the shortest labels first.
func allocateTabLabels(tabs []tabSize, room int) []int {
	widths := make([]int, len(tabs))
	total := 0
	for index, tab := range tabs {
		widths[index] = min(tab.natural, baseTabLabel)
		total += tab.need(widths[index])
	}

	for total > room {
		widest := -1
		for index, tab := range tabs {
			if widths[index] > min(1, tab.natural) && (widest < 0 || widths[index] > widths[widest]) {
				widest = index
			}
		}
		if widest < 0 {
			return widths
		}

		widths[widest]--
		total--
	}

	room -= total
	// The shortest labels become whole first.
	order := make([]int, len(tabs))
	for index := range order {
		order[index] = index
	}
	slices.SortStableFunc(order, func(a, b int) int { return tabs[a].natural - tabs[b].natural })
	for _, index := range order {
		grow := min(room, tabs[index].natural-widths[index])
		widths[index] += max(0, grow)
		room -= max(0, grow)
	}

	return widths
}
