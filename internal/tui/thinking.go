package tui

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type historyEntry struct {
	key      toolGroupKey
	tool     *core.ToolGroup
	thinking *core.ThinkingBlock
}

func (m model) historyEntries(workerID, requestID string, request core.Request) []historyEntry {
	thinking := m.data.Thinking[requestID]
	entries := make([]historyEntry, 0, len(request.ToolGroups)+len(thinking))
	toolIndex := 0
	addTools := func(end int) {
		for toolIndex < end {
			group := &request.ToolGroups[toolIndex]
			entries = append(entries, historyEntry{key: groupKey(workerID, requestID, *group), tool: group})
			toolIndex++
		}
	}

	for i := range thinking {
		block := &thinking[i]
		addTools(min(block.AfterToolGroups, len(request.ToolGroups)))
		key := toolGroupKey{workerID: workerID, turnID: block.TurnID, itemID: block.ItemID, thinking: requestID}
		entries = append(entries, historyEntry{key: key, thinking: block})
	}
	addTools(len(request.ToolGroups))
	return entries
}

func (m model) thinkingLines(key toolGroupKey, block core.ThinkingBlock, requestActive bool, width int) []string {
	s := m.theme()
	marker := "  "
	if m.focusedGroups[key.workerID] == key {
		marker = s.accent.Render("›") + " "
	}

	expanded := m.expandedGroups[key]
	toggle := "▸"
	if expanded {
		toggle = "▾"
	}

	label := toggle + " Thinking"
	labelWidth := max(1, width-2)
	if block.Summary && !block.Message && !block.Withheld {
		// Keep the event in time order, but display its text only in the
		// reasoning section, including while it is streaming.
		title := "Thinking · see Reasoning summary" + historyTime(block.StartedAt)
		return []string{marker + s.muted.Render(fit("▸ "+title, labelWidth))}
	}
	switch {
	case requestActive && block.FinishedAt.IsZero():
		preview := strings.TrimRightFunc(block.Text, unicode.IsSpace)
		lastLine := oneLine(preview[strings.LastIndexByte(preview, '\n')+1:])
		if lastLine != "" {
			label += " · "
			if overflow := ansi.StringWidth(label) + ansi.StringWidth(lastLine) - labelWidth; overflow > 0 {
				lastLine = ansi.TruncateLeft(lastLine, overflow+1, "…")
			}
			label += lastLine
		}
	case strings.TrimSpace(block.Text) == "" && block.CutBytes == 0:
		label += " (hidden by the provider)"
	case !block.FinishedAt.IsZero():
		if duration := historyDuration(block.StartedAt, block.FinishedAt); duration != "" {
			label += " · " + duration
		}
	}

	lines := []string{marker + s.muted.Render(fit(ansi.Truncate(label, labelWidth, "…"), labelWidth))}
	if !expanded {
		return lines
	}

	guide := s.border.Render("    │ ")
	if block.CutBytes > 0 {
		note := fmt.Sprintf("%d earlier bytes cut", block.CutBytes)
		lines = append(lines, guide+s.muted.Render(ansi.Truncate(note, max(1, width-6), "…")))
	}
	if text := clean(block.Text); text != "" {
		for _, line := range appendWrapped(nil, text, max(1, width-6)) {
			lines = append(lines, guide+s.code.Render(line))
		}
	}

	return lines
}

// workerMessageLines show a message the worker wrote between its steps, which is
// not the reply. Like a thinking block it folds to one line, here with the
// message's first line, and Ctrl+O shows the whole text.
func (m model) workerMessageLines(key toolGroupKey, block core.ThinkingBlock, width int) []string {
	s := m.theme()
	marker := "  "
	if m.focusedGroups[key.workerID] == key {
		marker = s.accent.Render("›") + " "
	}

	expanded := m.expandedGroups[key]
	toggle := "▸"
	if expanded {
		toggle = "▾"
	}

	text := clean(block.Text)
	label := toggle + " Message"
	labelWidth := max(1, width-2)
	if first := oneLine(strings.SplitN(strings.TrimSpace(text), "\n", 2)[0]); first != "" && !expanded {
		label += " · " + first
	}

	lines := []string{marker + s.muted.Render(fit(ansi.Truncate(label, labelWidth, "…"), labelWidth))}
	if !expanded {
		return lines
	}

	guide := s.border.Render("    │ ")
	if block.CutBytes > 0 {
		note := fmt.Sprintf("%d earlier bytes cut", block.CutBytes)
		lines = append(lines, guide+s.muted.Render(ansi.Truncate(note, max(1, width-6), "…")))
	}
	for _, line := range appendWrapped(nil, text, max(1, width-6)) {
		lines = append(lines, guide+line)
	}

	return lines
}
