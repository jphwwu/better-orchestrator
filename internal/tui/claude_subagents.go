package tui

import (
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const (
	// nativeSessionLifetime is how long the subagents of a Claude session
	// without a service stay after its last event while auto-close is off.
	nativeSessionLifetime = 24 * time.Hour
	// staleSubagentAfter is how long a running subagent may stay silent before its state is unknown.
	staleSubagentAfter = 2 * time.Hour
	claudeIDLabelRunes = 8
)

// withClaudeSubagents adds the Claude sessions to the tabs: the subagents of a
// private session to its tab, all others to the shared tab, which stands in
// as the last tab, without a service, while none runs. A positive lifetime leaves out a session
// of the shared tab once its last event is older; the TUI passes it while
// auto-close is off.
func withClaudeSubagents(tabs []sessionTab, sessions []local.ClaudeSubagentSession, now time.Time, lifetime time.Duration) []sessionTab {
	var shared []local.ClaudeSubagentSession
	for _, session := range sessions {
		if index := slices.IndexFunc(tabs, func(tab sessionTab) bool {
			return tab.info.ID == session.ID && (tab.info.IDSource == "" || tab.info.IDSource == "claude-session")
		}); index >= 0 {
			tabs[index].subagents = session.Subagents
			continue
		}

		// While auto-close is off the hook logs keep every session, so it
		// leaves once its last event is older than the lifetime. A subagent
		// still without a stop by then no longer runs.
		if lifetime > 0 && now.Sub(session.LastEvent) > lifetime {
			continue
		}

		if len(session.Subagents) > 0 {
			shared = append(shared, session)
		}
	}
	if len(shared) == 0 {
		return tabs
	}

	index := slices.IndexFunc(tabs, func(tab sessionTab) bool { return tab.info.ID == local.SharedSessionID })
	if index < 0 {
		info := local.SessionInfo{ID: local.SharedSessionID, Label: local.SharedSessionID, Shared: true}
		index = len(tabs)
		tabs = append(tabs, sessionTab{info: info})
	}

	distinguishConversations(shared)
	for _, session := range shared {
		tabs[index].subagents = append(tabs[index].subagents, session.Subagents...)
	}

	return tabs
}

// distinguishConversations adds the start of the Claude session ID to names
// that several sessions share, such as sessions without a title in one checkout.
func distinguishConversations(sessions []local.ClaudeSubagentSession) {
	count := make(map[string]int)
	prefix := func(session local.ClaudeSubagentSession) string {
		id := []rune(session.ClaudeID)
		return string(id[:min(len(id), claudeIDLabelRunes)])
	}
	byPrefix := make(map[string][]string)
	for _, session := range sessions {
		count[session.Subagents[0].Conversation]++
		key := prefix(session)
		byPrefix[key] = append(byPrefix[key], session.ID)
	}

	for _, session := range sessions {
		if session.ClaudeID == "" || count[session.Subagents[0].Conversation] < 2 {
			continue
		}

		short := prefix(session)
		// A common short ID or a long title can hide the only distinguishing
		// text. Put a distinct suffix of the derived identity first in that case.
		ids := byPrefix[short]
		for index := range session.Subagents {
			agent := &session.Subagents[index]
			name := strings.TrimPrefix(agent.Conversation+" · "+short, " · ")
			if len(ids) > 1 || lipgloss.Width(name) > 22 {
				if len(ids) > 1 {
					short = distinctEnds(ids)[slices.Index(ids, session.ID)]
				}
				name = short + " · " + agent.Conversation
			}
			agent.Conversation = name
		}
	}
}

// subagentHeading precedes the subagents of one conversation in both lists. It
// is short, so that the narrow list keeps room for the conversation's name.
func subagentHeading(agent local.ClaudeSubagent) string {
	if name := oneLine(agent.Conversation); name != "" {
		return "Subagents · " + name
	}

	return "Claude subagents"
}

// subagentHeadings counts the conversations of the tab's subagents.
func (m model) subagentHeadings() int {
	count, previous := 0, ""
	for index, agent := range m.claudeSubagents() {
		if index == 0 || agent.ConversationID != previous {
			count++
		}
		previous = agent.ConversationID
	}

	return count
}

// startsConversation reports whether the item at index is the first subagent
// of its conversation in items, which a heading precedes.
func (m model) startsConversation(items []workerListItem, index int) bool {
	if items[index].selection.kind != subagentRow {
		return false
	}
	if index == 0 || items[index-1].selection.kind != subagentRow {
		return true
	}

	a, b := items[index].selection, items[index-1].selection
	return a.sessionID != b.sessionID || a.conversationID != b.conversationID
}

func (m model) claudeSubagents() []local.ClaudeSubagent {
	if m.archive != nil {
		return nil
	}

	tab, _ := m.currentTab()
	return tab.subagents
}

func (m model) selectedClaudeSubagent() (local.ClaudeSubagent, bool) {
	if m.selectionLost || m.focusedSection != nil {
		return local.ClaudeSubagent{}, false
	}
	agents := m.claudeSubagents()
	if m.selectedNative == "" && len(m.data.Workers) == 0 && len(agents) > 0 {
		return agents[0], true
	}

	for _, agent := range agents {
		if agent.ID == m.selectedNative && agent.ConversationID == m.nativeConversation {
			return agent, true
		}
	}

	return local.ClaudeSubagent{}, false
}

func (m model) hasSelectedWorker() bool {
	return !m.selectionLost && m.selected >= 0 && m.selected < len(m.data.Workers) && m.selectedNative == "" && m.focusedSection == nil
}

func (s *theme) claudeSubagentEntry(agent local.ClaudeSubagent, name string, width, rows int, selected bool) []string {
	marker, style := "  ", s.text
	if selected {
		marker, style = s.active.Render("▌")+" ", s.bold
	}

	status := s.claudeSubagentStatus(agent)
	if rows == 1 {
		room := width - lipgloss.Width(marker+name) - 1
		if lipgloss.Width(status) > room {
			word, _ := subagentStatus(agent, time.Now())
			status = s.styledStatus(word)
			if lipgloss.Width(status) > room {
				glyph := statusGlyph(word)
				if word == "unknown" {
					glyph = "?" // Without the state word, ○ would look finished.
				}
				status = lipgloss.NewStyle().Foreground(s.statusColor(word)).Render(glyph)
			}
		}
		return []string{fit(marker+status+" "+style.Render(name), width)}
	}

	return []string{fit(marker+style.Render(name), width), fit(marker+status, width)}
}

// subagentStatus is "running", "finished", or "unknown" for a running subagent
// that has been silent too long, and the time its duration is measured to.
func subagentStatus(agent local.ClaudeSubagent, now time.Time) (status string, end time.Time) {
	switch {
	case !agent.FinishedAt.IsZero():
		return "finished", agent.FinishedAt
	case !agent.LastEventAt.IsZero() && now.Sub(agent.LastEventAt) > staleSubagentAfter:
		return "unknown", agent.LastEventAt
	default:
		return "running", now
	}
}

func (s *theme) claudeSubagentStatus(agent local.ClaudeSubagent) string {
	status, end := subagentStatus(agent, time.Now())
	line := s.styledStatus(status)
	if !agent.StartedAt.IsZero() {
		elapsed := max(0, end.Sub(agent.StartedAt)).Truncate(time.Second)
		line += s.muted.Render(" · " + elapsed.String())
	}

	return line
}

func (m model) claudeSubagentDetails(agent local.ClaudeSubagent, width int) []string {
	s := m.theme()
	lines := []string{fit(s.claudeSubagentStatus(agent), width), fit(s.muted.Render("Only Claude Code can direct this subagent."), width)}
	fields := []struct{ label, value string }{
		{"Type", agent.Type},
		{"Description", agent.Description},
		{"Agent ID", agent.ID},
		{"Started", subagentTime(agent.StartedAt)},
		{"Finished", subagentTime(agent.FinishedAt)},
		{"Transcript", agent.TranscriptPath},
	}
	for _, field := range fields {
		if value := oneLine(field.value); value != "" {
			lines = append(lines, wrapStyled(field.label+" · "+value, width, s.text)...)
		}
	}

	if agent.LastMessage != "" {
		lines = append(lines, "", s.bold.Render("Last message"))
		lines = append(lines, wrapStyled(clean(agent.LastMessage), width, s.text)...)
	}

	return lines
}

func subagentTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}

	return value.Local().Format(time.DateTime)
}
