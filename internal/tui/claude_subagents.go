package tui

import (
	"path/filepath"
	"slices"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/local"
)

const (
	// nativeSessionLifetime is how long a Claude tab stays after its last
	// event while auto-close is off.
	nativeSessionLifetime = 24 * time.Hour
	// staleSubagentAfter is how long a running subagent may stay silent before its state is unknown.
	staleSubagentAfter = 2 * time.Hour
	claudeIDLabelRunes = 8
)

// withClaudeSubagents adds the Claude sessions to the tabs: their subagents to
// the tab of the service with the same ID, else a tab of their own. A positive
// lifetime drops a tab of its own once its last event is older and no subagent
// in it runs; the TUI passes it while auto-close is off.
func withClaudeSubagents(tabs []sessionTab, sessions []local.ClaudeSubagentSession, now time.Time, lifetime time.Duration) []sessionTab {
	// nativeTab is a tab added here for a Claude session without a service.
	type nativeTab struct {
		index    int
		claudeID string
	}
	var added []nativeTab
	for _, session := range sessions {
		if index := slices.IndexFunc(tabs, func(tab sessionTab) bool { return tab.info.ID == session.ID }); index >= 0 {
			tabs[index].subagents = session.Subagents
			tabs[index].nativeDirectory = session.Directory
			continue
		}

		// While auto-close is off the hook logs keep every session, so a tab
		// of its own leaves once its last event is older than the lifetime
		// and none of its subagents runs.
		if lifetime > 0 && now.Sub(session.LastEvent) > lifetime && !slices.ContainsFunc(session.Subagents, func(agent local.ClaudeSubagent) bool {
			return agent.FinishedAt.IsZero()
		}) {
			continue
		}

		label := "Claude"
		if session.Title != "" {
			label += " · " + session.Title
		} else if session.Directory != "" {
			label += " · " + filepath.Base(session.Directory)
		}

		tabs = append(tabs, sessionTab{
			info:      local.SessionInfo{ID: session.ID, Label: label},
			subagents: session.Subagents, nativeDirectory: session.Directory,
		})
		added = append(added, nativeTab{index: len(tabs) - 1, claudeID: session.ClaudeID})
	}

	// Native tabs from one checkout share a label, so tell them apart by the Claude session ID.
	labelCount := make(map[string]int)
	for _, tab := range added {
		labelCount[tabs[tab.index].info.Label]++
	}
	for _, tab := range added {
		if labelCount[tabs[tab.index].info.Label] < 2 {
			continue
		}

		id := []rune(tab.claudeID)
		tabs[tab.index].info.Label += " · " + string(id[:min(len(id), claudeIDLabelRunes)])
	}

	return tabs
}

func (m model) claudeSubagents() []local.ClaudeSubagent {
	if m.archive != nil {
		return nil
	}

	tab, _ := m.currentTab()
	return tab.subagents
}

func (m model) selectedClaudeSubagent() (local.ClaudeSubagent, bool) {
	agents := m.claudeSubagents()
	if m.selectedNative == "" && len(m.data.Workers) == 0 && len(agents) > 0 {
		return agents[0], true
	}

	for _, agent := range agents {
		if agent.ID == m.selectedNative {
			return agent, true
		}
	}

	return local.ClaudeSubagent{}, false
}

func (m model) hasSelectedWorker() bool {
	return m.selected >= 0 && m.selected < len(m.data.Workers) && m.selectedNative == "" && m.focusedSection == nil
}

func (s *theme) claudeSubagentEntry(agent local.ClaudeSubagent, width, rows int, selected bool) []string {
	name := subagentName(agent)
	marker, style := "  ", s.text
	if selected {
		marker, style = s.active.Render("▌")+" ", s.bold
	}

	status := s.claudeSubagentStatus(agent)
	if rows == 1 {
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
	lines := []string{fit(s.claudeSubagentStatus(agent), width)}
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
