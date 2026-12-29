package tui

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type workerSectionKey struct {
	sessionID string
	mode      local.WorkerGrouping
	value     string
	legacyRun bool
	ownerID   string
}

type workerSection struct {
	key            workerSectionKey
	label          string
	source, number string
	cached         bool
	// detail follows the label in the heading: a run's cost sum.
	detail  string
	workers []sectionWorker
	start   time.Time
	working int
	waiting int
	ready   int
	unknown int
	markers attentionCounts
}

type sectionWorker struct {
	index int
	start time.Time
	state workerListState
}

type workerListState int

const (
	needsYou workerListState = iota
	needsCoordinator
	unknownRecipient
	unreadResults
	working
	readyRead
	unknownStatus
)

var stateLabels = [...]string{
	"For you", "To coordinator", "Owner unknown", "Unread results", "Working", "Ready, read", "Unknown status",
}

func (state workerListState) needsAttention() bool { return state <= unreadResults }

// listStateOf determines a worker's section and counts all its attention items,
// including unread results on a worker that is already working again.
func (m model) listStateOf(worker core.Worker) (workerListState, attentionCounts) {
	counts := countAttention(m.workerAttention(m.current, m.data, worker))
	switch {
	case counts[approvalAttention] > 0 || worker.Status == "awaiting approval":
		return needsYou, counts
	case counts[questionAttention] > 0:
		return m.questionListState(worker), counts
	case worker.Status == "awaiting answer":
		return unknownRecipient, counts
	case counts[failureAttention] > 0 || counts[replyAttention] > 0:
		return unreadResults, counts
	}
	switch classify(m.data, worker, counts) {
	case stateWorking:
		return working, counts
	case stateUnknown:
		return unknownStatus, counts
	default:
		return readyRead, counts
	}
}

func (m model) questionListState(worker core.Worker) workerListState {
	tab, _ := m.currentTab()
	state := unknownRecipient
	for _, id := range worker.RequestIDs {
		for _, question := range m.data.Requests[id].Questions {
			if question.State != "pending" {
				continue
			}
			switch workerQuestionOwner(tab, worker, question) {
			case personalQuestion:
				return needsYou
			case coordinatorQuestion:
				state = needsCoordinator
			}
		}
	}
	return state
}

func workingStatus(status string) bool {
	switch status {
	case "working", "queued", "canceling", "closing":
		return true
	default:
		return false
	}
}

func (m model) workerGrouping() local.WorkerGrouping {
	if m.settings == nil || m.settings.WorkerGrouping == "" {
		return local.GroupByConversation
	}

	return m.settings.WorkerGrouping
}

func (m model) flatWorkerList() bool {
	return m.workerGrouping() == local.GroupFlat
}

// boxTitleRoom is the room for a title in the top border of a box of the given
// width: box leaves four cells for the corners and the padding, and puts a
// space on each side of the title.
func boxTitleRoom(width int) int { return width - 6 }

// workersTitle is the title of the worker pane within room cells.
func (m model) workersTitle(room int) string {
	if m.combinedConversations() {
		return "Workers · all tabs"
	}
	if tab, ok := m.currentTab(); ok && (m.requested != "" || m.workerGrouping() != local.GroupByConversation) {
		prefix := "Tab "
		if m.requested != "" {
			prefix = "Tab only · "
		}
		name := cmp.Or(oneLine(tab.info.Label), oneLine(tab.info.ID))
		suffix := " · " + string(m.workerGrouping())
		if room-lipgloss.Width(prefix+suffix) < min(12, lipgloss.Width(name)) {
			suffix = ""
		}
		return prefix + conversationLabel(tab.info.ID, name, max(1, room-lipgloss.Width(prefix+suffix))) + suffix
	}
	if tab, ok := m.currentTab(); ok && !tab.info.Shared && m.workerGrouping() == local.GroupByConversation {
		if source := sourceLabel(tab.info.IDSource); source != "" {
			return "Workers · " + source + " · " + oneLine(tab.info.Label)
		}
	}
	title := "Workers"
	if !m.flatWorkerList() {
		title += " · by " + string(m.workerGrouping())
	}

	name := m.currentTabLabel("", "")
	if name == "" {
		return title
	}

	// A name that the header cuts anyway takes the title when it does not fit
	// beside the grouping; a short one follows the grouping and is cut by the
	// width.
	if lipgloss.Width(title+" · "+name) > room && lipgloss.Width(name) > maxTabLabel {
		return name
	}

	return title + " · " + name
}

// currentTabLabel is the full name of the selected tab between before and
// after, or nothing without a tab. The title of the worker pane carries it, so
// that the name shows whatever the header cuts.
func (m model) currentTabLabel(before, after string) string {
	tab, ok := m.currentTab()
	if !ok || oneLine(tab.info.Label) == "" {
		return ""
	}

	return before + oneLine(tab.info.Label) + after
}

// groupsWorkers reports whether the F2 view arranges the workers in sections,
// with or without the headers of those sections.
func (m model) groupsWorkers() bool {
	return !m.flatWorkerList() && len(m.data.Workers) > 0
}

// showsSectionHeaders reports whether the list shows a header per section. A
// single private session needs no conversation header until other services
// share the list.
func (m model) showsSectionHeaders() bool {
	if m.combinedConversations() {
		return true
	}
	if !m.groupsWorkers() {
		return false
	}

	if tab, ok := m.currentTab(); ok && !tab.info.Shared && m.workerGrouping() == local.GroupByConversation {
		return false
	}

	return true
}

func (m model) workerSections() []workerSection {
	if !m.groupsWorkers() {
		return nil
	}

	mode := m.workerGrouping()
	var sections []workerSection
	positions := make(map[workerSectionKey]int)
	addSection := func(key workerSectionKey) int {
		position := len(sections)
		positions[key] = position
		sections = append(sections, workerSection{key: key, label: key.value})
		return position
	}

	if mode == local.GroupByState {
		for _, label := range stateLabels {
			addSection(workerSectionKey{sessionID: m.current, mode: mode, value: label})
		}
	}

	for index, worker := range m.data.Workers {
		state, counts := m.listStateOf(worker)
		key := m.workerSectionKey(mode, worker, state)
		position, exists := positions[key]
		if !exists {
			position = addSection(key)
		}

		entry := sectionWorker{index: index, state: state}
		if len(worker.RequestIDs) > 0 {
			entry.start = m.data.Requests[worker.RequestIDs[0]].StartedAt
		}

		sections[position].addWorker(worker, entry, counts)
		if mode == local.GroupByRun {
			for _, id := range worker.RequestIDs {
				request := m.data.Requests[id]
				group := request.RunCostGroup
				runKey := workerSectionKey{sessionID: m.current, mode: mode, value: group}
				if _, exists := positions[runKey]; group != "" && !exists {
					position := addSection(runKey)
					sections[position].start = request.StartedAt
				}
			}
		}
	}

	if mode == local.GroupByState {
		sections = slices.DeleteFunc(sections, func(section workerSection) bool {
			switch section.label {
			case stateLabels[unreadResults], stateLabels[working], stateLabels[readyRead]:
				return false
			default:
				return len(section.workers) == 0 && !m.foldedSections[section.key] &&
					(m.focusedSection == nil || *m.focusedSection != section.key)
			}
		})
	}

	legacyLabels := make(map[string]int)
	for _, section := range sections {
		if section.key.legacyRun {
			legacyLabels[section.label]++
		}
	}
	for i := range sections {
		section := &sections[i]
		switch mode {
		case local.GroupByConversation:
			m.nameConversation(section)
		case local.GroupByRun:
			switch report, ok := m.data.RunCostReports[section.key.value]; {
			case section.key.legacyRun && legacyLabels[section.label] > 1:
				section.detail = "not reported"
				section.label += " · " + m.conversationLabel(*section)
			case ok && !section.key.legacyRun:
				section.label = cmp.Or(report.Label, report.RunID)
				if report.OwnerLabel != "" {
					section.label += " · " + report.OwnerLabel
				}
				visible := m.data.VisibleRunCost(section.key.value)
				section.detail = "full run " + report.Full.Summary
				if visible.Parts != report.Full.Parts {
					section.detail = "visible " + visible.Summary + " · " + section.detail
				}
				if report.LargestCreditStep != "" {
					section.detail += " · largest credit use: " + oneLine(report.LargestCreditStep)
				}
				if budget := report.Budget; budget != nil {
					switch {
					case budget.Error != "":
						section.detail = "budget unknown · " + section.detail
					case budget.RemainingNanoAIU != nil:
						section.detail = fmt.Sprintf("%d nano-AIU available · %d reserved · %s", *budget.RemainingNanoAIU, budget.ReservedNanoAIU, section.detail)
					default:
						section.detail = "budget unknown · " + section.detail
					}
				}
			case section.key.value == "":
				section.label = "No run label"
			default:
				section.detail = m.data.RunCostLine(section.key.value)
			}
		}

		slices.SortStableFunc(section.workers, func(a, b sectionWorker) int {
			if !a.state.needsAttention() || !b.state.needsAttention() {
				if order := cmp.Compare(a.state, b.state); order != 0 {
					return order
				}
			}

			return a.start.Compare(b.start)
		})
	}

	if mode != local.GroupByState {
		slices.SortStableFunc(sections, func(a, b workerSection) int {
			if (a.key.value == "") != (b.key.value == "") {
				if a.key.value == "" {
					return 1
				}
				return -1
			}

			if order := a.start.Compare(b.start); order != 0 {
				return order
			}

			return cmp.Or(cmp.Compare(a.label, b.label), cmp.Compare(a.key.value, b.key.value), cmp.Compare(a.key.ownerID, b.key.ownerID))
		})
	}

	return sections
}

func (section *workerSection) addWorker(worker core.Worker, entry sectionWorker, counts attentionCounts) {
	if len(section.workers) == 0 || entry.start.Before(section.start) {
		section.start = entry.start
	}

	section.workers = append(section.workers, entry)
	if workingStatus(worker.Status) {
		section.working++
	}

	switch {
	case entry.state == readyRead:
		section.ready++
	case entry.state == unknownStatus:
		section.unknown++
	case entry.state.needsAttention():
		section.waiting++
		for kind, count := range counts {
			section.markers[kind] += count
		}
	}
}

func (m model) workerSectionKey(mode local.WorkerGrouping, worker core.Worker, state workerListState) workerSectionKey {
	key := workerSectionKey{sessionID: m.current, mode: mode}
	switch mode {
	case local.GroupByRun:
		key.value = cmp.Or(worker.RunCostGroup, worker.RunLabel)
		// Older services supply the visible label without an owner-scoped run ID.
		if worker.RunCostGroup == "" && worker.RunLabel != "" {
			key.legacyRun, key.ownerID = true, worker.OwnerID
		}
	case local.GroupByState:
		key.value = stateLabels[state]
	default:
		if tab, ok := m.currentTab(); !ok || tab.info.Shared || !m.combinedConversations() {
			key.value = worker.OwnerID
		}
	}
	return key
}

func (m model) conversationLabel(section workerSection) string {
	owner := section.key.value
	if section.key.legacyRun {
		owner = section.key.ownerID
	}
	if owner == "" {
		return "No conversation"
	}

	fallback := core.NormalizeOwnerLabel(owner, "")
	label := fallback
	var sourceID string
	var sourceStart time.Time
	for _, entry := range section.workers {
		worker := m.data.Workers[entry.index]
		candidate := core.NormalizeOwnerLabel(owner, worker.OwnerLabel)
		if candidate == fallback {
			continue
		}

		if sourceID == "" || entry.start.Before(sourceStart) ||
			(entry.start.Equal(sourceStart) && worker.ID < sourceID) {
			label, sourceID, sourceStart = candidate, worker.ID, entry.start
		}
	}

	return label
}

func (m model) selectedSection() (workerSectionKey, bool) {
	if m.focusedSection != nil {
		return *m.focusedSection, true
	}
	if !m.hasSelectedWorker() || !m.showsSectionHeaders() {
		return workerSectionKey{}, false
	}

	return m.sectionKey(m.selected), true
}

func (m model) sectionKey(index int) workerSectionKey {
	mode := m.workerGrouping()
	worker := m.data.Workers[index]
	var state workerListState
	if mode == local.GroupByState {
		state, _ = m.listStateOf(worker)
	}

	return m.workerSectionKey(mode, worker, state)
}

func (m *model) focusSection(key workerSectionKey) {
	m.selectionLost = false
	m.focusedSection = &key
	m.selectedNative = ""
	m.focusedResult, m.offset = "", 0
	m.changes, m.detail = nil, nil
}

func (m *model) toggleSelectedSection() {
	if key, ok := m.selectedSection(); ok {
		m.toggleWorkerSection(key)
	}
}

// setFocusedSectionFolded folds or unfolds the section whose header is
// focused. It does nothing when the section already is in that state, and the
// selection stays on the header.
func (m *model) setFocusedSectionFolded(folded bool) {
	if m.focusedSection == nil || m.foldedSections[*m.focusedSection] == folded {
		return
	}

	key := *m.focusedSection
	m.toggleWorkerSection(key)
	if m.focusedSection == nil || *m.focusedSection != key {
		m.focusSection(key)
	}
}

func (m *model) toggleWorkerSection(key workerSectionKey) {
	for _, section := range m.workerSections() {
		if section.key != key {
			continue
		}

		if m.foldedSections[key] {
			delete(m.foldedSections, key)
			if m.focusedSection != nil && *m.focusedSection == key {
				// The Inbox's filter may list only some of the section's workers.
				listed := m.listedWorkers(section)
				if len(listed) == 0 {
					m.focusedSection = nil
					m.reconcileWorkerSections()
					return
				}

				index := listed[0].index
				if m.selected < len(m.data.Workers) && m.sectionKey(m.selected) == key {
					index = m.selected
				}
				m.selectWorker(index)
			}
		} else {
			if m.foldedSections == nil {
				m.foldedSections = make(map[workerSectionKey]bool)
			}
			m.foldedSections[key] = true
			if agent, selected := m.selectedClaudeSubagent(); selected {
				if linked, ok := m.linkedConversation(agent); ok && linked == key {
					m.focusSection(key)
				}
			}
			if m.hasSelectedWorker() && m.sectionKey(m.selected) == key {
				m.focusSection(key)
			}
		}
		return
	}
}

func (m *model) reconcileWorkerSections() {
	if !m.showsSectionHeaders() {
		m.focusedSection = nil
		return
	}

	if m.focusedSection != nil {
		for _, section := range m.workerSections() {
			if section.key == *m.focusedSection {
				return
			}
		}

		m.focusedSection = nil
	}
	if agent, selected := m.selectedClaudeSubagent(); selected {
		if key, linked := m.linkedConversation(agent); linked {
			delete(m.foldedSections, key)
		}
	}
	if m.hasSelectedWorker() {
		key := m.sectionKey(m.selected)
		if m.foldedSections[key] {
			m.focusSection(key)
		}
	}
}
