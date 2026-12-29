package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func (m model) sectionHeading(section workerSection, width int) string {
	s := m.theme()
	fold := "▾ "
	if m.foldedSections[section.key] {
		fold = "▸ "
	}
	if m.focusedSection != nil && *m.focusedSection == section.key {
		fold = "▌" + fold
	}

	background := s.palette.tab
	labelStyle := s.bold.Background(background)
	counts := section.countLabels(s, false)
	const preferredLabelWidth = 14
	if section.source != "" || section.number != "" || lipgloss.Width(fold+counts)+1+min(lipgloss.Width(section.label), preferredLabelWidth) > width {
		counts = section.countLabels(s, true)
	}

	if section.key.mode == local.GroupByState {
		labelStyle = labelStyle.Foreground(section.stateColor(s))
		if m.foldedSections[section.key] || section.key.value == stateLabels[unreadResults] {
			if markers := section.attentionMarkers(); markers != "" {
				counts = labelStyle.Render(markers+" ") + counts
			}
		}
	}

	labelWidth := max(0, width-lipgloss.Width(fold+counts)-1)
	text := oneLine(section.label)
	if section.detail != "" {
		text += " · " + oneLine(section.detail)
	}
	label := ansi.Truncate(text, labelWidth, "…")
	if section.key.mode == local.GroupByConversation {
		label = section.conversationHeading(labelWidth)
	}
	gap := strings.Repeat(" ", max(0, width-lipgloss.Width(fold+label+counts)))

	return s.bold.Foreground(s.palette.groupAccent).Background(background).Render(fold) +
		labelStyle.Render(label+gap) + counts
}

func (section workerSection) stateColor(s *theme) lipgloss.TerminalColor {
	switch section.key.value {
	case stateLabels[needsYou], stateLabels[needsCoordinator], stateLabels[unknownRecipient]:
		return stateNeedsYou.color(s)
	case stateLabels[unreadResults]:
		return stateReplyUnread.color(s)
	case stateLabels[working]:
		return stateWorking.color(s)
	case stateLabels[unknownStatus]:
		return stateUnknown.color(s)
	default:
		return stateReady.color(s)
	}
}

func (section workerSection) countLabels(s *theme, compact bool) string {
	style := s.text.Background(s.palette.tab)
	if section.key.mode == local.GroupByState {
		return style.Foreground(section.stateColor(s)).Render(strconv.Itoa(len(section.workers)))
	}

	var counts []string
	add := func(n int, marker, label string, color lipgloss.TerminalColor) {
		if n == 0 {
			return
		}

		text := fmt.Sprintf("%s %d %s", marker, n, label)
		if compact {
			text = marker + strconv.Itoa(n)
		}

		counts = append(counts, style.Foreground(color).Render(text))
	}

	add(section.working, stateWorking.glyph(), "working", stateWorking.color(s))
	markers := section.attentionMarkers()

	label := "need attention"
	if section.waiting == 1 {
		label = "needs attention"
	}
	if markers == "•" {
		label = "replies"
		if section.waiting == 1 {
			label = "reply"
		}
	}

	if markers == "" {
		markers = "!"
	}

	add(section.waiting, markers, label, s.palette.warning)
	add(section.ready, stateReady.glyph(), "ready", stateReady.color(s))
	add(section.unknown, stateUnknown.glyph(), "unknown", stateUnknown.color(s))
	return strings.Join(counts, style.Render(" "))
}

func (section workerSection) attentionMarkers() string {
	var markers string
	for kind, glyph := range [...]string{"◆", "?", "✕", "•"} {
		if section.markers[kind] > 0 {
			markers += glyph
		}
	}

	return markers
}

func (m model) workerRowName(worker core.Worker) string {
	name := oneLine(worker.DisplayName())
	if m.workerGrouping() == local.GroupByRun && worker.RunLabel != "" {
		if suffix, found := strings.CutPrefix(name, worker.RunLabel+" "); found {
			return suffix
		}
	}
	return name
}

func (m model) groupedWorkerEntry(worker core.Worker, info cardInfo, width int, selected bool, attention string) []string {
	return m.groupedWorkerEntryNumbered(worker, info, width, selected, attention, 0)
}

func (m model) groupedWorkerEntryNumbered(worker core.Worker, info cardInfo, width int, selected bool, attention string, number int) []string {
	s := m.theme()
	base, nameStyle := s.text, s.bold
	prefix := "  "
	if selected {
		base = base.Background(s.palette.selectedRow)
		nameStyle = base.Foreground(s.palette.groupAccent).Bold(true)
		prefix = base.Foreground(s.palette.groupAccent).Render("▌ ")
	}

	name := m.workerRowName(worker)
	if number > 0 {
		name = fmt.Sprintf("#%d %s", number, name)
	}
	if worker.ListActivity != nil {
		return m.activityWorkerEntry(worker, info, name, width, base, nameStyle, prefix, attention, number > 0)
	}

	info, resultDetail := info.compactResult()
	stateStyle := base.Foreground(info.color(s))
	glyph := stateStyle.Render(info.state.glyph() + " ")
	marker := base.Foreground(s.palette.warning).Render(attention)
	text := info.text()
	if lipgloss.Width(prefix+glyph+name+" "+text+attention) > width {
		text = info.word
	}
	// Give a name up to half the row before abbreviating a decision.
	// For longer names keep the full decision and truncate the name.
	if short, ok := strings.CutPrefix(text, "awaiting "); ok &&
		(short == "answer" || short == "approval") && lipgloss.Width(name)*2 <= width &&
		lipgloss.Width(prefix+glyph+name+" "+text+attention) > width &&
		lipgloss.Width(prefix+glyph+name+" "+short+attention) <= width {
		text = short
	}
	// Shorten the name to preserve decisions and both retry outcomes.
	keepStatus := (info.state == stateNeedsYou || info.warning != "" && info.completedAfterFailure) &&
		lipgloss.Width(prefix+glyph+"… "+text+attention) <= width
	if !keepStatus && lipgloss.Width(prefix+glyph+name+" "+text+attention) > width {
		// Keep the first warning or worktree note. The glyph already shows the state.
		note, _, hasNote := strings.Cut(text, partSeparator)
		if hasNote {
			text = note
		} else {
			text = firstWord(text)
		}
	}

	status := stateStyle.Render(text)
	nameWidth := max(1, width-lipgloss.Width(prefix+glyph+status+marker)-1)
	title := prefix + glyph + nameStyle.Render(ansi.Truncate(name, nameWidth, "…")) +
		base.Render(" ") + status + marker
	title += base.Render(strings.Repeat(" ", max(0, width-lipgloss.Width(title))))

	detailWidth := max(0, width-lipgloss.Width(prefix))
	muted := base.Foreground(s.palette.muted)
	if m.isNarrow() {
		// A narrow row has no room for the branch.
		info.branch = ""
	}
	var details []string
	if resultDetail != "" {
		details = append(details, base.Foreground(s.palette.warning).Render(resultDetail))
	}
	showOwner := m.workerGrouping() == local.GroupByState
	if showOwner && info.requestNote != "" && worker.ProgressCheck == nil {
		// Keep the conversation next to the notice, before the branch and
		// runtime. A second width limit here would cut even short labels.
		room := detailWidth - lipgloss.Width(resultDetail+partSeparator)
		if room > 0 {
			details = append(details, muted.Render(workerConversationLabel(worker, room)))
		}
		showOwner = false
	}
	if worker.ProgressCheck != nil {
		details = append(details, base.Foreground(s.palette.warning).Render(progressCheckLabel))
		if activity := latestWorkerActivity(worker); activity != "" {
			details = append(details, muted.Render(activity))
		}
	}
	detail := strings.Join(details, base.Render(partSeparator))
	room := detailWidth - lipgloss.Width(detail)
	if detail != "" {
		room -= lipgloss.Width(partSeparator)
	}
	if room > 0 {
		parts, activity := groupedWorkerParts(worker, room, showOwner)
		if metadata := s.branchThen(info, room, parts, activity, base, muted); metadata != "" {
			if detail != "" {
				detail += base.Render(partSeparator)
			}
			detail += metadata
		}
	}

	// The padding carries the background of a selected row to the border.
	detail = ansi.Truncate(detail, detailWidth, "…")
	detail += base.Render(strings.Repeat(" ", max(0, detailWidth-lipgloss.Width(detail))))
	return []string{fit(title, width), prefix + detail}
}

// groupedWorkerParts is the second row of a grouped entry in parts: what names
// the worker's kind, model and context usage, and its latest activity, which
// gives way first when the row is short.
func groupedWorkerParts(worker core.Worker, width int, showOwner bool) (parts []rowPart, activity string) {
	if worker.ProgressCheck == nil {
		activity = workerActivity(worker)
	}
	if showOwner {
		parts = append(parts, rowPart{text: workerConversationLabel(worker, max(8, width/3))})
	}

	if strings.HasPrefix(activity, "✕ ") {
		parts = append(parts, rowPart{text: activity})
		activity = ""
	}

	kind := oneLine(worker.Kind)
	if kind == "" {
		kind = worker.Runtime.Label()
	}

	if kind != "" {
		parts = append(parts, rowPart{text: ansi.Truncate(kind, max(9, width/3), "…")})
	}

	if model := effectiveWorkerModel(worker); model != "" {
		parts = append(parts, shortModelName(worker))
	}

	if worker.Usage != nil && worker.Usage.ContextPercent != nil {
		parts = append(parts, rowPart{text: contextPercentLabel(*worker.Usage.ContextPercent)})
	} else if effort := effectiveWorkerEffort(worker); effort != "" {
		parts = append(parts, rowPart{text: oneLine(effort)})
	}

	return parts, activity
}

func workerConversationLabel(worker core.Worker, width int) string {
	owner := core.NormalizeOwnerLabel(worker.OwnerID, worker.OwnerLabel)
	if owner == "" {
		owner = "No conversation"
	}
	return conversationLabel(worker.OwnerID, owner, width)
}

// The project name alone cannot distinguish two Codex chats in one checkout.
func conversationLabel(id, label string, width int) string {
	label = oneLine(label)
	const hashWidth = 8
	if lipgloss.Width(label) <= width || len(id) < hashWidth || !strings.HasPrefix(label, "Codex · ") {
		return ansi.Truncate(label, width, "…")
	}

	hash := id[:hashWidth]
	prefix, found := strings.CutSuffix(label, " · "+hash)
	if !found {
		return ansi.Truncate(label, width, "…")
	}
	if width < hashWidth+len("Codex ") {
		return ansi.Truncate(hash, width, "")
	}
	return ansi.Truncate(prefix, width-hashWidth-1, "…") + " " + hash
}

// firstWord is the text up to the first comma or space.
func firstWord(text string) string {
	if end := strings.IndexAny(text, ", "); end > 0 {
		return text[:end]
	}

	return text
}
