package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// toolGroupKey names one tool group, or the summary line of a request when
// summary holds the request's ID. Both can be focused and expanded.
type toolGroupKey struct {
	workerID string
	turnID   string
	itemID   string
	summary  string
}

func groupKey(workerID string, group core.ToolGroup) toolGroupKey {
	return toolGroupKey{workerID: workerID, turnID: group.TurnID, itemID: group.ItemID}
}

func summaryKey(workerID, requestID string) toolGroupKey {
	return toolGroupKey{workerID: workerID, summary: requestID}
}

// hasSummary reports whether a request's tool groups fold into a summary line.
// A request that is still queued or running keeps its groups open, so the user
// follows what the worker does.
func hasSummary(request core.Request) bool {
	if len(request.ToolGroups) == 0 {
		return false
	}

	switch request.Status {
	case "completed", "failed", "canceled", "interrupted":
		return true
	default:
		return false
	}
}

// focusOrder lists what Ctrl+P and Ctrl+N visit: the summary of every finished
// request, and the groups of the requests that are open.
func (m model) focusOrder(worker core.Worker) []toolGroupKey {
	var keys []toolGroupKey
	for _, requestID := range worker.RequestIDs {
		request := m.data.Requests[requestID]
		if hasSummary(request) {
			key := summaryKey(worker.ID, requestID)
			keys = append(keys, key)
			if !m.expandedGroups[key] {
				continue
			}
		}

		for _, group := range request.ToolGroups {
			keys = append(keys, groupKey(worker.ID, group))
		}
	}

	return keys
}

// focusedKey is the focused summary or group. A group that a folded summary
// hides counts as its summary, for example after its request finished.
func (m model) focusedKey(worker core.Worker) (toolGroupKey, bool) {
	key, focused := m.focusedGroups[worker.ID]
	if !focused || key.summary != "" {
		return key, focused
	}

	for _, requestID := range worker.RequestIDs {
		request := m.data.Requests[requestID]
		summary := summaryKey(worker.ID, requestID)
		if hasSummary(request) && !m.expandedGroups[summary] && slices.ContainsFunc(request.ToolGroups, func(group core.ToolGroup) bool {
			return groupKey(worker.ID, group) == key
		}) {
			return summary, true
		}
	}

	return key, true
}

func (m *model) focusGroup(direction int) {
	if len(m.data.Workers) == 0 {
		return
	}

	worker := m.data.Workers[m.selected]
	keys := m.focusOrder(worker)
	if len(keys) == 0 {
		return
	}

	current, _ := m.focusedKey(worker)
	index := slices.Index(keys, current)
	if index == -1 && direction < 0 {
		index = len(keys)
	}

	m.focusedGroups[worker.ID] = keys[min(max(index+direction, 0), len(keys)-1)]
	m.focusedResult = ""
	m.followGroup = true
}

func (m *model) toggleGroup() {
	if len(m.data.Workers) == 0 {
		return
	}

	key, focused := m.focusedKey(m.data.Workers[m.selected])
	if !focused {
		return
	}

	m.focusedGroups[key.workerID] = key

	if m.expandedGroups[key] {
		delete(m.expandedGroups, key)
	} else {
		m.expandedGroups[key] = true
	}

	m.focusedResult = ""
	m.followGroup = true
}

// summaryLine folds a finished request's tool groups into one line: how many
// steps it took, how long it ran, how its latest test run ended, and whether
// a step failed or an approval was denied.
func (m model) summaryLine(key toolGroupKey, request core.Request, focused bool, width int) string {
	s := m.theme()

	marker := "  "
	if focused {
		marker = s.accent.Render("›") + " "
	}

	toggle := "▸"
	if m.expandedGroups[key] {
		toggle = "▾"
	}

	steps := fmt.Sprintf("%d steps", len(request.ToolGroups))
	if len(request.ToolGroups) == 1 {
		steps = "1 step"
	}

	line := marker + lipgloss.NewStyle().Foreground(s.palette.groupAccent).Render(toggle) + " " + s.muted.Render(steps)
	separator := s.muted.Render(" · ")
	if duration := requestDuration(request); duration != "" {
		line += separator + s.muted.Render(duration)
	}

	if test := request.LatestTest(); test != nil {
		line += separator + s.muted.Render("tests ")
		switch test.Result {
		case "passed":
			line += s.success.Render("✓")
		case "failed":
			line += s.failure.Render("✕")
		default:
			line += s.muted.Render("?")
		}
	}

	if failed := countGroups(request.ToolGroups, "failed"); failed > 0 {
		line += separator + s.failure.Render(fmt.Sprintf("%d failed", failed))
	}

	denied := 0
	for _, approval := range request.Approvals {
		if approval.State == "denied" {
			denied++
		}
	}
	if denied > 0 {
		line += separator + s.failure.Render(fmt.Sprintf("%d denied", denied))
	}

	return fit(line, width)
}

// addToolGroups adds what a request shows between its task and its reply: the
// summary line of a finished request, and its tool groups unless the summary
// is folded. A request that is still open shows its groups only.
func (m model) addToolGroups(view *historyView, worker core.Worker, requestID string, request core.Request, focus toolGroupKey, width int) {
	if hasSummary(request) {
		key := summaryKey(worker.ID, requestID)
		if focus == key {
			view.focused = len(view.text)
		}

		view.add(lineTarget{group: key}, m.summaryLine(key, request, focus == key, width))
		if !m.expandedGroups[key] {
			return
		}
	}

	for _, group := range request.ToolGroups {
		key := groupKey(worker.ID, group)
		if focus == key {
			view.focused = len(view.text)
		}

		if group.Status == "declined" && group.ItemID != "" && slices.ContainsFunc(request.Approvals, func(approval core.Approval) bool {
			return approval.ItemID == group.ItemID && isGrantedCodexEscalation(worker.Runtime, approval)
		}) {
			group.Status = codexSandboxRerun
		}

		view.add(lineTarget{group: key}, m.groupLines(worker.ID, group, width)...)
	}
}

func countGroups(groups []core.ToolGroup, status string) int {
	count := 0
	for _, group := range groups {
		if group.Status == status {
			count++
		}
	}

	return count
}

// requestDuration is how long a request ran, such as "52s" or "2m 10s". It is
// empty when the request has no start or finish time.
func requestDuration(request core.Request) string {
	if request.StartedAt.IsZero() || request.FinishedAt.IsZero() || request.FinishedAt.Before(request.StartedAt) {
		return ""
	}

	seconds := int(request.FinishedAt.Sub(request.StartedAt).Round(time.Second) / time.Second)
	switch {
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return joinUnits(seconds/60, "m", seconds%60, "s")
	default:
		return joinUnits(seconds/3600, "h", seconds%3600/60, "m")
	}
}

func joinUnits(major int, majorUnit string, minor int, minorUnit string) string {
	if minor == 0 {
		return fmt.Sprintf("%d%s", major, majorUnit)
	}

	return fmt.Sprintf("%d%s %d%s", major, majorUnit, minor, minorUnit)
}

func (m model) groupLines(workerID string, group core.ToolGroup, width int) []string {
	s := m.theme()

	key := groupKey(workerID, group)
	marker := "  "
	if m.focusedGroups[workerID] == key {
		marker = s.accent.Render("›") + " "
	}

	expanded := m.expandedGroups[key]
	toggle := "▸"
	if expanded {
		toggle = "▾"
	}

	label := toggle + " " + group.Kind
	if group.Call != "" {
		label += " " + oneLine(group.Call)
	}
	status := lipgloss.NewStyle().Foreground(s.statusColor(group.Status)).Render(statusGlyph(group.Status) + " " + clean(group.Status))
	labelWidth := max(1, width-2-lipgloss.Width(status)-1)
	line := marker + s.text.Render(fit(ansi.Truncate(label, labelWidth, "…"), labelWidth)) + " " + status

	lines := []string{line}
	if !expanded {
		return lines
	}

	guide := s.border.Render("    │ ")
	inner := max(1, width-6)
	add := func(text string, style lipgloss.Style) {
		for _, part := range strings.Split(ansi.Hardwrap(text, inner, true), "\n") {
			lines = append(lines, guide+style.Render(part))
		}
	}
	if group.Call != "" {
		add("Call "+clean(group.Call), s.bold)
	}

	if group.Output == "" {
		add("No output", s.muted)
	} else {
		add("Output", s.bold)
		add(strings.TrimSuffix(clean(group.Output), "\n"), s.code)
	}

	result := "Result " + clean(group.Status)
	if group.ExitCode != nil {
		result += fmt.Sprintf(" (exit %d)", *group.ExitCode)
	}
	add(result, lipgloss.NewStyle().Foreground(s.statusColor(group.Status)))
	return lines
}

func appendWrapped(lines []string, text string, width int) []string {
	return append(lines, strings.Split(ansi.Hardwrap(text, width, true), "\n")...)
}
