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

type historySection string

const (
	historyPrompt    historySection = "prompt"
	historyTimeline  historySection = "history"
	historyReasoning historySection = "reasoning"
	historyReply     historySection = "reply"
)

type historySectionKey struct {
	session, worker, request string
	section                  historySection
}

type historySectionMode uint8

const (
	historyDefault historySectionMode = iota
	historyFull
	historyFolded
)

func (m model) compactConversation() bool {
	return m.archive == nil && !m.compactShown() && !m.inboxShown() && !m.isNarrow()
}

func (m model) historyKey(workerID, requestID string, section historySection) historySectionKey {
	session := m.current
	if m.archive != nil {
		session = m.archive.workers[m.archive.selected].Session.ID
	}
	return historySectionKey{session: session, worker: workerID, request: requestID, section: section}
}

func (m model) historyRequest(workerID, requestID string) (core.Request, bool) {
	request, ok := m.data.Requests[requestID]
	return request, ok && (request.WorkerID == "" || request.WorkerID == workerID)
}

func (m model) conversationMetadata(worker core.Worker, width int) string {
	s := m.theme()
	runtime := oneLine(worker.Runtime.Label())
	model := shortModelName(worker).text
	effort := oneLine(effectiveWorkerEffort(worker))
	if effort == "" {
		effort = "unknown"
	}
	role := oneLine(worker.Role)
	if role == "" {
		role = "role unknown"
	}
	prefix, suffix := runtime+" · ", " · Effort "+effort+" · "+role
	if kind := oneLine(worker.Kind); kind != "" && lipgloss.Width(prefix+model+suffix+partSeparator+kind) <= width {
		suffix += partSeparator + kind
	}
	return s.muted.Render(prefix + fit(model, min(lipgloss.Width(model), max(1, width-lipgloss.Width(prefix+suffix)))) + suffix)
}

func (m model) addHistorySection(view *historyView, section historySection, label string, style lipgloss.Style,
	body historyView, limit, width int, resultID string,
) {
	key := view.section
	key.section = section
	view.section = key
	mode := m.historySections[key]
	if resultID != "" && resultID == m.focusedResult {
		mode = historyFull
	}

	marker := "▾"
	preview := mode == historyDefault && (body.preview || limit > 0 && len(body.text) > limit)
	switch {
	case mode == historyFolded:
		marker = "▸"
	case mode == historyDefault && limit > 0 && len(body.text) > limit:
		body.text = body.text[:limit]
		body.targets = body.targets[:limit]
	}

	header := marker + " " + label
	if preview {
		header = strings.TrimRight(ansi.Truncate(header, max(0, width-2), ""), " ") + " …"
	}
	view.add(lineTarget{sectionButton: true, preview: preview, resultID: resultID}, fit(style.Render(header), width))
	if mode == historyFolded {
		return
	}

	if body.focused >= 0 && body.focused < len(body.text) {
		view.focused = len(view.text) + body.focused
	}
	for i, line := range body.text {
		view.add(body.targets[i], line)
	}
}

func sectionTextView(target lineTarget, lines ...string) historyView {
	view := historyView{focused: -1}
	view.add(target, lines...)
	return view
}

func historyTime(at time.Time) string {
	if at.IsZero() {
		return " · time unavailable"
	}

	return " · " + at.Local().Format(time.TimeOnly)
}

func timedHistoryEntry(label string, at time.Time) string {
	if at.IsZero() {
		return label
	}
	return at.Local().Format(time.TimeOnly) + " · " + label
}

func promptTime(request core.Request) string {
	if !request.SubmittedAt.IsZero() {
		return historyTime(request.SubmittedAt)
	}
	if !request.StartedAt.IsZero() {
		return " · started" + historyTime(request.StartedAt)
	}
	return historyTime(time.Time{})
}

func (m model) promptSection(view *historyView, request core.Request, width int, roots markdownRoots, raw bool) {
	label := "Prompt"
	if request.Sequence > 1 {
		label = "Follow-up prompt"
		if width < 50 {
			label = "Follow-up"
		}
	}
	label += " · " + senderLabel(request.Sender)
	status, timestamp := " · "+oneLine(request.Status), promptTime(request)
	if lipgloss.Width(label+status+timestamp) <= width-4 || timestamp == historyTime(time.Time{}) || request.Status == "queued" {
		label += status
	}
	label += timestamp
	style := m.theme().bold.Foreground(m.theme().palette.coordinator)
	if request.Sender == core.User {
		style = style.Foreground(m.theme().palette.user)
	}

	body := sectionTextView(lineTarget{}, m.messageLines(request.Task, width, style, roots, raw)...)
	if strings.TrimSpace(request.Task) == "" {
		body = sectionTextView(lineTarget{}, m.theme().muted.Render("Prompt unavailable"))
	}

	limit := m.historyTextLimit(width, 3, raw)
	m.addHistorySection(view, historyPrompt, label, style, body, limit, width, "")
}

func (m model) reasoningSection(view *historyView, requestID string, width int) {
	s := m.theme()
	label := "Reasoning summary"
	var summaries []core.ThinkingBlock
	withheld := false
	for _, block := range m.data.Thinking[requestID] {
		switch {
		case block.Message:
		case block.Withheld:
			withheld = true
		case block.Summary && (strings.TrimSpace(block.Text) != "" || block.CutBytes > 0):
			summaries = append(summaries, block)
		}
	}
	body := historyView{focused: -1}
	switch {
	case len(summaries) > 0:
		latest := summaries[len(summaries)-1]
		label += historyTime(latest.StartedAt)
		if len(summaries) > 1 {
			label += fmt.Sprintf(" · %d parts", len(summaries))
		}
		key := view.section
		key.section = historyReasoning
		if m.historySections[key] == historyDefault && m.compactConversation() {
			body.preview = len(summaries) > 1
			summaries = summaries[len(summaries)-1:]
		}
		for _, block := range summaries {
			target := lineTarget{reasoningItem: toolGroupKey{
				workerID: view.section.worker, thinking: requestID, turnID: block.TurnID, itemID: block.ItemID,
			}}
			if len(summaries) > 1 {
				body.add(target, s.muted.Render(strings.TrimPrefix(historyTime(block.StartedAt), " · ")))
			}
			if block.CutBytes > 0 {
				body.add(target, s.muted.Render(fmt.Sprintf("%d earlier bytes cut", block.CutBytes)))
			}
			body.add(target, quoted(clean(block.Text), width, s.muted, s.text)...)
		}
	case withheld:
		label += " · withheld"
	default:
		label += " · unavailable"
	}
	limit := m.historyTextLimit(width, 2, false)
	m.addHistorySection(view, historyReasoning, label, s.bold, body, limit, width, "")
}

func replyHeading(request core.Request) string {
	switch request.Status {
	case "completed":
		if strings.TrimSpace(request.Reply) == "" {
			return "Worker reply · completed · unavailable"
		}
		return "Worker reply · final"
	case "failed", "canceled", "interrupted":
		if strings.TrimSpace(request.Reply) == "" {
			return "Worker reply · " + request.Status + " · unavailable"
		}
		return "Worker reply · partial · " + request.Status
	case "queued", "working", "canceling", "awaiting approval", "awaiting answer":
		if strings.TrimSpace(request.Reply) == "" {
			return "Worker reply · pending"
		}
		return "Worker reply · in progress"
	default:
		return "Worker reply · completion unknown"
	}
}

func (m model) replySection(view *historyView, requestID string, request core.Request, width int, roots markdownRoots, raw bool) {
	if request.Status == "queued" && request.Reply == "" {
		return
	}
	s := m.theme()
	label := replyHeading(request)
	target := lineTarget{}
	if m.archive == nil && request.HasResult() && request.Error == "" {
		target.resultID = requestID
		if !request.ResultRead && !m.readResults[requestID] {
			label = strings.Replace(label, "Worker reply", "Worker reply · unread", 1)
		}
	}
	if request.Model != "" {
		label += " · " + oneLine(request.Model)
	}
	if !request.FinishedAt.IsZero() {
		label += historyTime(request.FinishedAt)
	}
	var body historyView
	if strings.TrimSpace(request.Reply) != "" {
		body = sectionTextView(target, m.messageLines(request.Reply, width, s.success, roots, raw)...)
	}
	limit := m.historyTextLimit(width, 3, raw)
	m.addHistorySection(view, historyReply, label, s.bold, body, limit, width, target.resultID)
}

func (m model) historyTextLimit(width, lines int, raw bool) int {
	if !m.compactConversation() || raw {
		return 0
	}
	if width < 50 {
		return lines - 1
	}
	return lines
}

var sectionActions = map[string]historySection{
	"history-prompt": historyPrompt, "history-timeline": historyTimeline,
	"history-reasoning": historyReasoning, "history-reply": historyReply,
}

func (m *model) toggleHistorySection(key historySectionKey, hasPreview bool) {
	if key.request == "" {
		return
	}
	if m.historySections == nil {
		m.historySections = make(map[historySectionKey]historySectionMode)
	}
	mode := m.historySections[key]
	if key.section == historyReply && key.request == m.focusedResult {
		// F3 displays the full reply regardless of the previous fold state.
		mode = historyFull
	}
	delete(m.focusedGroups, key.worker)
	if mode == historyFull || mode == historyDefault && !hasPreview {
		m.historySections[key] = historyFolded
	} else {
		m.historySections[key] = historyFull
		if key.section == historyTimeline {
			if m.expandedGroups == nil {
				m.expandedGroups = make(map[toolGroupKey]bool)
			}
			m.expandedGroups[summaryKey(key.worker, key.request)] = true
		}
	}
	m.focusedResult, m.followGroup = "", false
}

func (m *model) toggleVisibleHistorySection(section historySection, lines historyView, start, height int) (historySectionKey, int) {
	// Use the last request with this heading on screen, then the request
	// containing the first visible line if its heading has scrolled away.
	index := -1
	for i := start; i < min(start+height, len(lines.targets)); i++ {
		target := lines.targets[i]
		if target.sectionButton && target.section.section == section {
			index = i
		}
	}
	if index < 0 && start < len(lines.targets) {
		key := lines.targets[start].section
		key.section = section
		index = lines.sectionIndex(key)
	}
	if index < 0 {
		return historySectionKey{}, 0
	}
	target := lines.targets[index]
	m.toggleHistorySection(target.section, target.preview)
	return target.section, max(0, index-start)
}

func (h historyView) sectionIndex(key historySectionKey) int {
	return slices.IndexFunc(h.targets, func(target lineTarget) bool {
		return target.sectionButton && target.section == key
	})
}
