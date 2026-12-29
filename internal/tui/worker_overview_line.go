package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type workerOverviewCounts struct {
	sessions, agents, active, quiet, questions, coordinator, personal, unassigned, failedChecks int
	partial                                                                                     bool
}

func (m model) attentionCoverageMissing() bool {
	return m.err != nil || m.discoverIncomplete || m.discoverErr != nil
}

// Older snapshots still use the original header and cards until a service
// supplies the request-scoped projection.
func (m model) hasWorkerOverview() bool {
	hasActivity := func(w core.Worker) bool { return w.ListActivity != nil }
	if slices.ContainsFunc(m.data.Workers, hasActivity) {
		return true
	}
	for _, tab := range m.sessions {
		if slices.ContainsFunc(tab.data.Workers, hasActivity) {
			return true
		}
	}
	return false
}

func (m model) workerOverview() workerOverviewCounts {
	return m.workerOverviewFor("")
}

func (m model) workerOverviewFor(sessionID string) workerOverviewCounts {
	counts := workerOverviewCounts{partial: !m.discovered || m.discoverErr != nil || m.err != nil ||
		sessionID == "" && m.discoverIncomplete}
	type conversation struct{ session, owner string }
	conversations := make(map[conversation]bool)
	for _, tab := range m.sessions {
		if sessionID != "" && tab.info.ID != sessionID {
			continue
		}
		if m.discoverErr != nil || tab.info.ID == m.current && m.err != nil {
			continue
		}
		if tab.view != nil && tab.view.Legacy() && tab.info.ID != m.current {
			counts.partial = true
		}
		data := tab.data
		if tab.info.ID == m.current {
			data = m.data
		}
		for _, agent := range tab.subagents {
			// A native agent can share the conversation of a BO worker.
			id := conversation{session: tab.info.ID}
			if tab.info.Shared || agent.ConversationID != tab.info.ID {
				id.owner = agent.ConversationID
			}
			if agent.ConversationID == "" {
				counts.partial = true
			} else {
				conversations[id] = true
			}
			counts.agents++
			status, _ := subagentStatus(agent, m.now())
			switch {
			case agent.Lost || status == "unknown":
				counts.partial = true
			case status == "running":
				counts.active++
			}
		}
		if len(data.HistoryProblems) > 0 || data.Requests == nil && (tab.workers > 0 || tab.working > 0 || tab.approvals > 0) {
			counts.partial = true
		}
		if !tab.info.Shared && (len(tab.subagents) == 0 || len(data.Workers) > 0) {
			conversations[conversation{session: tab.info.ID}] = true
		}
		for _, worker := range data.Workers {
			if tab.info.Shared && worker.OwnerID != "" {
				conversations[conversation{session: tab.info.ID, owner: worker.OwnerID}] = true
			}
			counts.addWorker(tab, data, worker)
		}
	}
	counts.sessions = len(conversations)
	return counts
}

func (c *workerOverviewCounts) addWorker(tab sessionTab, data core.Snapshot, worker core.Worker) {
	c.agents++
	switch {
	case workingStatus(worker.Status):
		c.active++
		if (worker.Stalled != nil || worker.ModelSilence != nil) && !providerPermissionWait(worker) {
			c.quiet++
		}
	case !knownStatus(worker.Status):
		c.partial = true
	}
	// A standalone CLI worker has no conversation. Its requests still
	// count in full unless a pending question has no known recipient.
	var approvals, questions int
	for _, id := range worker.RequestIDs {
		request, found := data.Requests[id]
		if !found {
			c.partial = true
			continue
		}
		for _, approval := range request.Approvals {
			if approval.State == "pending" {
				approvals++
			}
		}
		for _, question := range request.Questions {
			if question.State != "pending" {
				continue
			}
			questions++
			switch workerQuestionOwner(tab, worker, question) {
			case coordinatorQuestion:
				c.coordinator++
			case personalQuestion:
				c.personal++
			case unassignedQuestion:
				c.unassigned++
				c.partial = true
			}
		}
	}
	if worker.Status == "awaiting approval" && approvals == 0 ||
		worker.Status == "awaiting answer" && questions == 0 {
		c.partial = true
	}
	c.questions += questions
	c.personal += approvals
	if latest, found := data.Requests[worker.LatestRequestID]; found {
		if latest.Check != nil && latest.Check.Status == "failed" {
			c.failedChecks++
		}
	} else if worker.LatestRequestID != "" {
		c.partial = true
	}
}

func (m model) workerOverviewLine() string {
	scope, sessionID := "All tabs", ""
	if m.requested != "" {
		if m.current == "" {
			return ""
		}
		scope, sessionID = "Current tab", m.current
	}
	counts := m.workerOverviewFor(sessionID)
	if counts.agents == 0 && !counts.partial {
		return ""
	}
	coverage := ""
	personal := fmt.Sprintf("%d for you", counts.personal)
	if counts.partial {
		coverage = "Partial"
		if counts.personal == 0 {
			personal = "? for you"
		}
	}
	activity := fmt.Sprintf("%d active %d quiet", counts.active, counts.quiet)
	questions := ""
	if counts.coordinator > 0 {
		questions = fmt.Sprintf("%d coord", counts.coordinator)
	}
	if counts.unassigned > 0 {
		questions = strings.TrimSpace(questions + fmt.Sprintf(" %d unknown", counts.unassigned))
	}
	checks := ""
	if counts.failedChecks > 0 {
		checks = fmt.Sprintf("%d check ✕", counts.failedChecks)
	}
	wide := []string{scope, coverage, countLabel(counts.sessions, "session"), countLabel(counts.agents, "agent"), activity}
	if counts.questions > 0 {
		wide = append(wide, countLabel(counts.questions, "question"))
	}
	if counts.coordinator > 0 {
		wide = append(wide, fmt.Sprintf("%d to coordinator", counts.coordinator))
	}
	if counts.unassigned > 0 {
		wide = append(wide, fmt.Sprintf("%d owner unknown", counts.unassigned))
	}
	if counts.failedChecks > 0 {
		wide = append(wide, countLabel(counts.failedChecks, "failed check"))
	}
	wide = append(wide, personal)
	compact := []string{scope, coverage,
		countLabel(counts.sessions, "session") + " " + countLabel(counts.agents, "agent"),
		activity, questions, checks, personal}
	narrow := []string{scope, coverage, fmt.Sprintf("%ds %da", counts.sessions, counts.agents), activity, questions, checks, personal}
	for _, labels := range [][]string{wide, compact, narrow} {
		var line []string
		for _, label := range labels {
			if label != "" {
				line = append(line, label)
			}
		}
		if text := " " + strings.Join(line, partSeparator); lipgloss.Width(text) <= m.width {
			return text
		}
	}
	if counts.partial {
		return " " + scope + " · Partial · " + personal
	}
	return fmt.Sprintf(" %s · %ds %da · %s", scope, counts.sessions, counts.agents, personal)
}

func countLabel(count int, singular string) string {
	if count != 1 {
		singular += "s"
	}
	return fmt.Sprintf("%d %s", count, singular)
}
