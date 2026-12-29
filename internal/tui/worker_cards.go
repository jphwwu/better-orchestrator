package tui

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func (m model) workerList(width int, g geometry) []string {
	s := m.theme()
	agents := m.claudeSubagents()

	entries := m.workerListEntries(g)
	if len(entries) == 0 {
		tab, _ := m.currentTab()
		lines := m.emptyListLines(width)
		if !tab.info.Shared && m.closedWorkers == 0 {
			lines = append(lines, "", s.muted.Render("Workers that this"), s.muted.Render("session starts appear"), s.muted.Render("here."))
		}
		return lines
	}

	var lines, labels []string
	var numbers map[workerListSelection]int
	if g.compact {
		numbers = m.compactWorkerNumbers()
	}
	list := m
	for _, entry := range entries {
		if entry.selection.sessionID != list.current {
			for _, tab := range m.sessions {
				if tab.info.ID == entry.selection.sessionID {
					list = m.listModel(tab)
					agents, labels = tab.subagents, nil
					break
				}
			}
		}

		switch entry.selection.kind {
		case sectionRow:
			lines = append(lines, m.sectionHeading(*entry.section, width))
			continue
		case subagentRow:
			if entry.heading {
				lines = append(lines, fit(s.bold.Render(subagentHeading(agents[entry.index])), width))
			}

			if labels == nil {
				// All subagent entries have the same height. A single line
				// needs room for the status glyph next to the selection marker.
				room := width - 2
				if entry.rows == 1 {
					room -= 2
				}
				labels = subagentLabels(agents, max(1, room))
			}
			lines = append(lines, s.claudeSubagentEntry(agents[entry.index], labels[entry.index], width, entry.rows, entry.selected)...)
			continue
		}

		worker := list.data.Workers[entry.index]
		if cause := list.failureCause(worker); cause != "" {
			worker.LatestActivity = "✕ " + cause
		}
		counts := countAttention(list.workerAttention(list.current, list.data, worker))
		info := list.cardInfo(worker)
		marker := ""
		if counts[replyAttention] > 0 && !info.completedAfterFailure {
			marker += "•"
		}
		if counts[failureAttention] > info.olderUnreadFailures {
			marker += "✕"
		}
		if counts[questionAttention] > 0 && worker.Status != "awaiting answer" {
			marker += "?"
		}
		if m.showsSectionHeaders() && counts[approvalAttention] > 0 && worker.Status != "awaiting approval" {
			marker += "◆"
		}

		if marker != "" {
			marker = " " + marker
		}
		switch {
		case numbers[entry.selection] > 0:
			lines = append(lines, list.groupedWorkerEntryNumbered(worker, info, width, entry.selected, marker, numbers[entry.selection])...)
		case m.showsSectionHeaders(), entry.rows == workerEntryRows && worker.ListActivity != nil && (g.compact || !m.flatWorkerList()):
			lines = append(lines, list.groupedWorkerEntry(worker, info, width, entry.selected, marker)...)
		case entry.rows == workerCardRows:
			lines = append(lines, s.workerCard(worker, info, width, entry.selected, marker)...)
		default:
			lines = append(lines, s.workerEntry(worker, info, width, entry.selected, marker, m.isNarrow())...)
		}
	}

	return lines
}

// workerCard is the bordered card of the flat list: the glyph and name in the
// border, then four rows: the state with its time, the branch with its changes
// (a reviewer has its kind there), the kind with the latest activity, and the
// runtime with the model.
func (s *theme) workerCard(worker core.Worker, info cardInfo, width int, selected bool, marker string) []string {
	name := oneLine(worker.DisplayName())
	prefix := ""
	if selected {
		prefix = "▌ "
	}

	titleStyle := s.muted.Bold(true)
	if selected {
		titleStyle = s.accent
	}

	nameWidth := max(1, width-6-lipgloss.Width(prefix)-2-lipgloss.Width(marker))
	title := " " + titleStyle.Render(prefix) + info.state.styled(s) + titleStyle.Render(" "+ansi.Truncate(name, nameWidth, "…")+marker) + " "

	kind := ""
	if text := oneLine(worker.Kind); text != "" {
		kind = s.code.Render("[" + ansi.Truncate(text, width-6, "…") + "]")
	}
	activity := workerActivity(worker)
	bodyWidth := width - 4

	body := []string{info.styledText(s, lipgloss.NewStyle())}
	if info.completedAfterFailure && lipgloss.Width(info.word) > bodyWidth {
		// Prefer a complete retry outcome to a clipped warning. Keep
		// the unread history on its own row below these short labels.
		body = nil
		for _, part := range strings.Split(info.word, partSeparator) {
			body = append(body, lipgloss.NewStyle().Foreground(info.color(s)).Render(part))
		}
	}
	if note := info.resultDetail(); note != "" {
		body = append(body, s.warning.Render(note))
	}
	switch branch := s.branchRow(info, bodyWidth, lipgloss.NewStyle()); {
	case branch != "":
		body = append(body, branch)
		if kind != "" && activity != "" {
			activity = kind + " " + s.text.Render(activity)
		} else if kind != "" {
			activity = kind
		} else if activity != "" {
			activity = s.text.Render(activity)
		}
		if activity != "" {
			body = append(body, activity)
		}
	default:
		if kind != "" {
			body = append(body, kind)
		}
		if activity != "" {
			body = append(body, s.text.Render(activity))
		}
	}

	runtime := worker.Runtime.Label()
	model := workerModelSummary(worker, bodyWidth-lipgloss.Width(runtime)-3)
	body = append(body, s.muted.Render(runtime+" · "+model))
	body = body[:min(len(body), workerCardRows-2)]

	card := s.framed(title, body, width, workerCardRows, selected)
	if approval := workerApprovalSummary(worker); approval != "" {
		border := s.border
		if selected {
			border = s.active
		}

		// The corners and the closing dash take three columns. Without room
		// for a readable label, the plain bottom border stays.
		room := width - 3
		if room >= 4 {
			label := ansi.Truncate(" "+approval+" ", room, "…")
			line := strings.Repeat("─", room-lipgloss.Width(label))
			card[len(card)-1] = border.Render("╰"+line) + s.muted.Render(label) + border.Render("─╯")
		}
	}

	return card
}

// workerEntry is the two-row entry of a short or narrow list. The first row
// has the glyph, the name, the state and its time; the name keeps its room
// longest, so the time goes first. The second row of a writing worker is
// branchThen: the branch with its changes, the runtime, the kind, the model and
// the latest activity. Below 65 columns, and for a worker without a branch, it
// is the runtime, the kind with the activity, and the model.
func (s *theme) workerEntry(worker core.Worker, info cardInfo, width int, selected bool, attentionMarker string, narrow bool) []string {
	marker := "  "
	nameStyle := s.text
	if selected {
		marker = s.active.Render("▌") + " "
		nameStyle = s.bold
	}

	info, resultDetail := info.compactResult()
	resultPrefix := ""
	if resultDetail != "" {
		resultPrefix = s.warning.Render(resultDetail) + " · "
	}
	name := oneLine(worker.DisplayName())
	glyph := info.state.styled(s) + " "
	status := s.entryState(info, width-lipgloss.Width(marker+glyph)-lipgloss.Width(name)-2-lipgloss.Width(attentionMarker)) + attentionMarker
	nameWidth := max(1, width-lipgloss.Width(marker+glyph)-2-lipgloss.Width(status))
	title := marker + glyph + nameStyle.Render(ansi.Truncate(name, nameWidth, "…")) + "  " + status

	activity := workerActivity(worker)
	runtime := worker.Runtime.Label()
	if !narrow && info.branch != "" {
		// Next to a branch the row is short, so the model comes before the
		// activity, and the approval mode is left to the card.
		name, effort := workerModelSettings(worker)
		parts := append(textParts(runtime, oneLine(worker.Kind)), name, rowPart{text: effort})
		if worker.Usage != nil && worker.Usage.ContextPercent != nil {
			parts = append(parts, rowPart{text: contextPercentLabel(*worker.Usage.ContextPercent)})
		}
		second := marker + resultPrefix + s.branchThen(info, width-lipgloss.Width(marker+resultPrefix), parts, activity, lipgloss.NewStyle(), s.muted)
		return []string{fit(title, width), fit(second, width)}
	}

	if approval := workerApprovalSummary(worker); approval != "" {
		if lipgloss.Width(marker+runtime+" · "+approval) > width {
			runtime = approval + " · " + runtime
		} else {
			runtime += " · " + approval
		}
	}
	detailWidth := max(0, width-lipgloss.Width(marker+resultPrefix+runtime)-3)
	summary := workerModelSummary(worker, min(width/2, detailWidth))
	reserveSummary := effectiveWorkerModel(worker) != "" || (worker.Usage != nil && worker.Usage.ContextPercent != nil)
	if reserveSummary {
		detailWidth = max(0, detailWidth-lipgloss.Width(summary)-3)
	}

	var details []string
	if kind := oneLine(worker.Kind); kind != "" {
		kindWidth := detailWidth
		if activity != "" {
			kindWidth /= 2
		}
		details = append(details, ansi.Truncate(kind, max(1, kindWidth), "…"))
	}
	if activity != "" {
		details = append(details, activity)
	}
	detail := ansi.Truncate(strings.Join(details, " · "), detailWidth, "…")
	if detail != "" {
		summary = detail + " · " + summary
	}
	summary = runtime + " · " + summary

	second := marker + resultPrefix + s.muted.Render(summary)

	return []string{fit(title, width), fit(second, width)}
}

// entryState is the state text of a compact entry within room cells: with its
// time when there is room, else the word, else cut short.
func (s *theme) entryState(info cardInfo, room int) string {
	text := info.text()
	if lipgloss.Width(text) > room {
		text = info.word
	}

	return lipgloss.NewStyle().Foreground(info.color(s)).Render(text)
}

func workerApprovalSummary(worker core.Worker) string {
	if worker.Role != writingRole {
		return ""
	}
	if worker.AskApprovals {
		return "Ask first"
	}

	return "No approval"
}

func workerModelSummary(worker core.Worker, width int) string {
	if worker.Usage == nil || worker.Usage.ContextPercent == nil {
		return fitModelSettings(worker, width)
	}

	percent := contextPercentLabel(*worker.Usage.ContextPercent)
	// The same model and effort as the table's MODEL column, then the context.
	model := fitModelSettings(worker, width-lipgloss.Width(percent)-3)
	if model == "" {
		return ansi.Truncate(percent, width, "…")
	}

	return model + partSeparator + percent
}

func shortModelSettings(worker core.Worker) string {
	name, effort := workerModelSettings(worker)
	return modelSettingsText(name.text, effort)
}

func fitModelSettings(worker core.Worker, width int) string {
	name, effort := workerModelSettings(worker)
	label := name.textWithin(width)
	if name.withoutVersion != "" {
		// Keep the full label when the separator would take all remaining room.
		if left := width - lipgloss.Width(label); left >= 0 && left <= lipgloss.Width(partSeparator) {
			return label
		}
	}
	return ansi.Truncate(modelSettingsText(label, effort), width, "…")
}

func modelSettingsText(name, effort string) string {
	if effort == "" {
		return name
	}
	return name + partSeparator + effort
}

func workerModelSettings(worker core.Worker) (name rowPart, effort string) {
	model := effectiveWorkerModel(worker)
	effort = effectiveWorkerEffort(worker)
	if (worker.Runtime == core.RuntimeOpenCode || worker.Runtime == core.RuntimeClaudeCode || worker.Runtime == core.RuntimeCopilot) && effort == "" {
		return rowPart{text: modelSettingLabel(model)}, ""
	}
	if model == "" && effort == "" {
		return rowPart{text: defaultModelSetting}, ""
	}

	return shortModelName(worker), modelSettingLabel(effort)
}

var modelVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

func shortModelName(worker core.Worker) rowPart {
	name := modelSettingLabel(effectiveWorkerModel(worker))
	gptName, found := strings.CutPrefix(name, "gpt-")
	if !found {
		return rowPart{text: name}
	}

	version, family, hasFamily := strings.Cut(gptName, "-")
	if !hasFamily {
		return rowPart{text: gptName}
	}

	if worker.Runtime != "" && worker.Runtime != core.RuntimeCodex {
		return rowPart{text: family}
	}
	if family != "" && modelVersion.MatchString(version) {
		return rowPart{text: family + " " + version, withoutVersion: family}
	}
	return rowPart{text: gptName}
}

const progressCheckLabel = "Check progress"

func latestWorkerActivity(worker core.Worker) string {
	activity := oneLine(worker.LatestActivity)
	if activity == worker.Status {
		return ""
	}
	return activity
}

func workerActivity(worker core.Worker) string {
	activity := latestWorkerActivity(worker)
	if worker.ProgressCheck != nil {
		if activity == "" {
			return progressCheckLabel
		}
		return progressCheckLabel + partSeparator + activity
	}
	if worker.Stalled == nil {
		return activity
	}

	stall := stallText(worker.Stalled)
	if activity == "" {
		return stall
	}
	return stall + " · " + activity
}

// stallText words a stall for the worker list and the conversation header.
func stallText(stall *core.Stall) string {
	quiet := time.Duration(stall.Seconds) * time.Second
	if quiet < time.Minute {
		return fmt.Sprintf("Stalled for %d s", stall.Seconds)
	}
	return fmt.Sprintf("Stalled for %d min", int(quiet/time.Minute))
}
