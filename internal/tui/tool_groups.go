package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// toolGroupKey names an expandable tool group, thinking block or request summary.
type toolGroupKey struct {
	workerID  string
	requestID string
	turnID    string
	itemID    string
	summary   string
	thinking  string // request ID for a thinking block
}

func groupKey(workerID, requestID string, group core.ToolGroup) toolGroupKey {
	return toolGroupKey{workerID: workerID, requestID: requestID, turnID: group.TurnID, itemID: group.ItemID}
}

func summaryKey(workerID, requestID string) toolGroupKey {
	return toolGroupKey{workerID: workerID, summary: requestID}
}

// A queued or running request keeps its history visible.
func (m model) hasSummary(requestID string, request core.Request) bool {
	if len(request.ToolGroups) == 0 && len(m.data.Thinking[requestID]) == 0 {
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
// request, and the groups and thinking blocks of the requests that are open.
func (m model) focusOrder(worker core.Worker) []toolGroupKey {
	var keys []toolGroupKey
	for _, requestID := range worker.RequestIDs {
		request := m.data.Requests[requestID]
		if m.hasSummary(requestID, request) {
			key := summaryKey(worker.ID, requestID)
			keys = append(keys, key)
			if !m.expandedGroups[key] {
				continue
			}
		}

		for _, entry := range m.historyEntries(worker.ID, requestID, request) {
			keys = append(keys, entry.key)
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
		if m.hasSummary(requestID, request) && !m.expandedGroups[summary] && slices.ContainsFunc(m.historyEntries(worker.ID, requestID, request), func(entry historyEntry) bool {
			return entry.key == key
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
func (m model) summaryLine(key toolGroupKey, request core.Request, selectedMCPServers []string, runtime core.Runtime, focused bool, width int) string {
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

	if uses := request.MCPUsage(selectedMCPServers, runtime); len(uses) > 0 {
		parts := make([]string, len(uses))
		for i, use := range uses {
			// A runtime that does not name the server has no count: "?"
			// instead of a 0 that would read as "never called".
			parts[i] = use.Server + " ?"
			if use.Attributable {
				parts[i] = fmt.Sprintf("%s %d", use.Server, use.CallCount())
				if use.FailedCount() > 0 {
					parts[i] += fmt.Sprintf(" (%d failed)", use.FailedCount())
				}
			}
		}
		line += separator + s.muted.Render("MCP "+strings.Join(parts, ", "))
	}

	failed, denied := request.StepCounts()
	if failed > 0 {
		line += separator + s.failure.Render(fmt.Sprintf("%d failed", failed))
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
	if loss := request.ContextLoss; loss != nil {
		view.add(lineTarget{}, wrapStyled("Context lost · Check the interrupted task "+oneLine(loss.ResendRequestID), width, m.theme().warning)...)
	}
	finished := m.hasSummary(requestID, request)
	if finished {
		key := summaryKey(worker.ID, requestID)
		if focus == key {
			view.focused = len(view.text)
		}

		view.add(lineTarget{group: key}, m.summaryLine(key, request, worker.MCPServers, worker.Runtime, focus == key, width))
		if !m.expandedGroups[key] {
			for _, message := range request.SentNow {
				if message.Sender == core.User {
					view.add(lineTarget{}, wrapStyled(userMessageLabel(message)+" · "+clean(message.Text), width, m.theme().text)...)
				}
			}
			return
		}
	}

	for _, entry := range m.historyEntries(worker.ID, requestID, request) {
		if focus == entry.key {
			view.focused = len(view.text)
		}

		target := lineTarget{group: entry.key}
		if entry.thinking != nil && entry.thinking.Message {
			view.add(target, m.workerMessageLines(entry.key, *entry.thinking, width)...)
			continue
		}
		if entry.thinking != nil {
			view.add(target, m.thinkingLines(entry.key, *entry.thinking, !finished, width)...)
			continue
		}

		group := *entry.tool
		if message, ok := userMessageStep(request, group); ok {
			group.Kind = userMessageLabel(message)
		}
		if group.Status == "declined" && group.ItemID != "" && slices.ContainsFunc(request.Approvals, func(approval core.Approval) bool {
			return approval.ItemID == group.ItemID && isGrantedCodexEscalation(worker.Runtime, approval)
		}) {
			group.Status = codexSandboxRerun
			group.Outcome, group.OutcomeReason = "", ""
		}

		view.add(target, m.groupLines(entry.key, request, group, width)...)
	}
}

// The service numbers these steps within the request. Text alone cannot
// distinguish two readers sending the same instruction.
func userMessageStep(request core.Request, group core.ToolGroup) (core.SentNowMessage, bool) {
	suffix, ok := strings.CutPrefix(group.ItemID, "sent-now-")
	if !ok || group.Kind != "message sent now" || group.TurnID != "" {
		return core.SentNowMessage{}, false
	}
	n, err := strconv.Atoi(suffix)
	if err != nil || n < 1 || n > len(request.SentNow) {
		return core.SentNowMessage{}, false
	}
	message := request.SentNow[n-1]
	return message, message.Sender == core.User && message.Text == group.Call
}

func userMessageLabel(message core.SentNowMessage) string {
	if message.ConfirmedLate {
		return "User · confirmed late"
	}
	return "User · confirmed"
}

// requestDuration is how long a request ran, such as "52s" or "2m 10s". It is
// empty when the request has no start or finish time.
func requestDuration(request core.Request) string {
	return historyDuration(request.StartedAt, request.FinishedAt)
}

func historyDuration(started, finished time.Time) string {
	if started.IsZero() || finished.IsZero() || finished.Before(started) {
		return ""
	}

	seconds := int(finished.Sub(started).Round(time.Second) / time.Second)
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

func (m model) groupLines(key toolGroupKey, request core.Request, group core.ToolGroup, width int) []string {
	s := m.theme()

	marker := "  "
	if m.focusedGroups[key.workerID] == key {
		marker = s.accent.Render("›") + " "
	}

	expanded := m.expandedGroups[key]
	var diagnostic core.StepFailure
	if expanded || group.TestDiagnostic != nil {
		diagnostic, _ = request.StepDiagnostic(group)
	}
	call := group.Call
	if diagnostic.HidesInvocation() {
		call = diagnostic.Command
	}
	toggle := "▸"
	if expanded {
		toggle = "▾"
	}

	label := toggle + " " + group.Kind
	if call != "" {
		label += " " + oneLine(call)
	}
	statusName := outcomeStatus(group)
	status := lipgloss.NewStyle().Foreground(s.statusColor(statusName)).Render(statusGlyph(statusName) + " " + clean(outcomeLabel(group)))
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
	if call != "" {
		add("Call "+clean(call), s.bold)
	}

	outputLoading := m.archive == nil && m.liveView != nil && !m.liveView.HasOutput(group.TUIKey(key.requestID))
	if !diagnostic.HidesInvocation() {
		switch {
		case outputLoading:
			add("Loading output…", s.muted)
		case group.Output == "":
			add("No output", s.muted)
		default:
			add("Output", s.bold)
			add(strings.TrimSuffix(clean(group.Output), "\n"), s.code)
		}
	}

	result := "Result " + clean(outcomeLabel(group))
	if group.ExitCode != nil {
		result += fmt.Sprintf(" (exit %d)", *group.ExitCode)
	}
	if group.OutcomeReason != "" {
		result += ": " + clean(group.OutcomeReason)
	}
	add(result, lipgloss.NewStyle().Foreground(s.statusColor(statusName)))
	if !outputLoading || group.TestDiagnostic != nil {
		if diagnostic.SandboxEvidence != "" {
			evidence := diagnostic.SandboxEvidence.Label()
			if (group.Kind == "exec" || group.Kind == "bash") && diagnostic.ExitCode == nil {
				evidence += " · exit code unknown"
			}
			add(evidence, s.bold)
			if diagnostic.HidesInvocation() || diagnostic.Reason != group.OutcomeReason && !strings.Contains(group.Output, diagnostic.Reason) {
				add(clean(diagnostic.Reason), s.text)
			}
			add(diagnostic.NextCheck, s.muted)
		}
	}
	return lines
}

func appendWrapped(lines []string, text string, width int) []string {
	return append(lines, strings.Split(ansi.Hardwrap(text, width, true), "\n")...)
}

// outcomeLabel is what a step shows as its state: the outcome of an exec
// step, or the runtime's status for every other step.
func outcomeLabel(group core.ToolGroup) string {
	if group.Outcome == "" {
		return group.Status
	}

	return group.Outcome.Label()
}

// outcomeStatus is the status whose color and glyph a step shows.
func outcomeStatus(group core.ToolGroup) string {
	switch group.Outcome {
	case "":
		return group.Status
	case core.OutcomeRan:
		return "completed"
	default:
		return "failed"
	}
}
