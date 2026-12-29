package tui

import (
	"cmp"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type questionOwner int

const (
	coordinatorQuestion questionOwner = iota
	personalQuestion
	unassignedQuestion
)

func workerQuestionOwner(tab sessionTab, worker core.Worker, question core.Question) questionOwner {
	if question.Secret {
		return personalQuestion
	}
	for _, prompt := range question.Prompts {
		if prompt.IsSecret {
			return personalQuestion
		}
	}
	if worker.ListActivity != nil {
		if worker.ListActivity.HasCoordinator {
			return coordinatorQuestion
		}
		return unassignedQuestion
	}
	if worker.OwnerID != "" || tab.info.ID != "" && !tab.info.Shared && tab.client != nil {
		return coordinatorQuestion
	}
	return unassignedQuestion
}

func (m model) workerRowStatus(worker core.Worker, info cardInfo) (word string, since time.Time) {
	list := worker.ListActivity
	request := m.data.Requests[list.RequestID]
	switch {
	case worker.Status == "awaiting approval" || request.HasPendingApproval():
		for _, approval := range request.Approvals {
			if approval.State == "pending" {
				return "Your approval", approval.RequestedAt
			}
		}
		return "Your approval", time.Time{}
	case worker.Status == "awaiting answer" || request.HasPendingQuestion():
		word := "Owner unknown"
		for _, q := range request.Questions {
			if q.State != "pending" {
				continue
			}
			switch workerQuestionOwner(sessionTab{}, worker, q) {
			case personalQuestion:
				return "Your answer", q.RequestedAt
			case coordinatorQuestion:
				word, since = "Ask coordinator", q.RequestedAt
			default:
				since = q.RequestedAt
			}
		}
		return word, since
	case worker.Status == "working":
		switch {
		case providerPermissionWait(worker):
			return "Permission wait", time.Time{}
		case worker.HeavySlot != nil && worker.HeavySlot.Waiting:
			return "Waiting for slot", time.Time{}
		case !list.TestStartedAt.IsZero():
			return "Test running", list.TestStartedAt
		case worker.Stalled != nil:
			return "stalled", time.Time{}
		case worker.ModelSilence != nil:
			return "Quiet", time.Time{}
		case strings.HasPrefix(worker.LatestActivity, "Reconnecting to the model provider"):
			return "Reconnecting", time.Time{}
		}
	case worker.Status == "ready" && request.Status == "completed":
		if info.warning != "" {
			return info.warning, time.Time{}
		}
		if !info.completedAfterFailure && worker.Role == writingRole && !worker.Commit.NoCommit() &&
			request.Commits != nil && *request.Commits == 0 {
			return "no commit", time.Time{}
		}
		return "completed", time.Time{}
	case worker.Status == "ready" && request.Status == "interrupted":
		return "interrupted", time.Time{}
	}
	return info.word, time.Time{}
}

func providerPermissionWait(worker core.Worker) bool {
	return (worker.ModelSilence != nil && worker.ModelSilence.PendingPermission != "") ||
		(worker.Stalled != nil && worker.Stalled.PendingPermission != "")
}

func (m model) activityWorkerEntry(worker core.Worker, info cardInfo, name string, width int, base, nameStyle lipgloss.Style, prefix, attention string, numbered bool) []string {
	s := m.theme()
	list := worker.ListActivity
	status, since := m.workerRowStatus(worker, info)
	age := rowAge(m.now(), list.ObservedAt)
	if age != "" {
		age += " ago"
	}
	activity := latestWorkerActivity(worker)
	switch status {
	case "Quiet", "stalled":
		activity, age = "No model event", silenceText(worker)
	case "Your approval", "Your answer", "Ask coordinator", "Owner unknown":
		activity, age = "Waiting for a decision", rowAge(m.now(), since)
	case "Permission wait":
		activity, age = "Runtime awaits permission", silenceText(worker)
	case "Test running":
		if activity == "" {
			activity = "Running test"
		}
		if width < 50 {
			activity = strings.TrimPrefix(activity, "Running ")
		}
		age = rowAge(m.now(), since)
	}
	if worker.ProgressCheck != nil && worker.Status == "working" {
		activity, age = workerActivity(worker), rowAge(m.now(), worker.ProgressCheck.LastProgress)
		if age != "" {
			age += " ago"
		}
	}
	resultDetail := info.resultDetail()
	if resultDetail != "" {
		if info.olderUnreadFailures > 0 && !strings.Contains(attention, "✕") {
			attention += " ✕"
		}
		if activity == "" {
			activity, age, resultDetail = resultDetail, "", ""
		}
	}
	if activity == "" {
		activity = "No activity reported"
	}

	glyph := info.state.glyph() + " "
	stateStyle := base.Foreground(info.color(s))
	marker := base.Foreground(s.palette.warning).Render(attention)
	task := oneLine(list.Task)
	if task == "" {
		task = name
		if !numbered && worker.Name == "" && m.ambiguousWorkerName(worker) {
			task = m.shortWorkerID(worker) + " " + task
		}
	}
	if task == "" {
		task = "Task unavailable"
	}
	// A successful follow-up must not hide an earlier interruption when
	// the model and the latest activity already fill the second line.
	if status == "completed" && info.requestNote == "prior interruption" &&
		lipgloss.Width(prefix+glyph+task+" "+status+partSeparator+info.requestNote+attention) <= width {
		status += partSeparator + info.requestNote
		resultDetail = info.olderFailuresText()
	}
	titleWidth := max(1, width-lipgloss.Width(prefix+glyph+status+attention)-1)
	if name != "" && task != name {
		switch {
		case lipgloss.Width(name+partSeparator+task)+1 <= titleWidth:
			task = name + partSeparator + task
		case numbered:
			if titleWidth >= 16 {
				task = ansi.Truncate(name, titleWidth/2, "…") + partSeparator + task
			} else {
				task = name
			}
		}
	}
	title := prefix + stateStyle.Render(glyph) + nameStyle.Render(ansi.Truncate(task, titleWidth, "…")) +
		base.Render(" ") + stateStyle.Render(status) + marker

	detailWidth := max(0, width-lipgloss.Width(prefix))
	model := listModel(worker, width < 50)
	// Keep an effort suffix visible when a long model needs shortening.
	modelRoom := max(0, detailWidth-10)
	if lipgloss.Width(model) > modelRoom {
		if left, suffix, ok := strings.Cut(model, " "); ok && strings.LastIndexByte(suffix, ' ') >= 0 {
			i := strings.LastIndexByte(suffix, ' ')
			tail := suffix[i:]
			model = ansi.Truncate(left+" "+suffix[:i], max(0, modelRoom-lipgloss.Width(tail)), "…") + tail
		}
		model = ansi.Truncate(model, modelRoom, "…")
	}
	activityRoom := max(0, detailWidth-lipgloss.Width(model+partSeparator))
	if age != "" && lipgloss.Width(age)+5 > activityRoom {
		age = strings.TrimSuffix(age, " ago")
	}
	if age != "" && lipgloss.Width(age)+3 <= activityRoom {
		activityRoom -= lipgloss.Width(age) + 1
	} else {
		age = ""
	}
	detail := ansi.Truncate(activity, activityRoom, "…")
	if age != "" {
		detail += " " + age
	}
	detail = model + partSeparator + detail
	if resultDetail != "" && lipgloss.Width(detail+partSeparator+resultDetail) <= detailWidth {
		detail += partSeparator + resultDetail
	} else if older := info.olderFailuresText(); older != "" && info.completedAfterFailure && width >= 40 {
		// A completed retry also has an unread history. Preserve its age.
		detail = model + partSeparator + older
		if age != "" {
			detail += " " + age
		}
	}
	if strings.HasPrefix(info.requestNote, "WIP saved") && !strings.Contains(detail, "WIP saved") {
		detail = model + partSeparator + "WIP saved"
	}
	if room := detailWidth - lipgloss.Width(detail+partSeparator); room >= minCardBranchCells && !m.isNarrow() {
		if branch := s.branchRow(info, room, base); branch != "" {
			detail += partSeparator + branch
		}
	}

	pad := func(row string) string {
		row = ansi.Truncate(row, width, "…")
		return row + base.Render(strings.Repeat(" ", max(0, width-lipgloss.Width(row))))
	}
	return []string{pad(title), pad(prefix + base.Foreground(s.palette.muted).Render(detail))}
}

func rowAge(now, at time.Time) string {
	if at.IsZero() {
		return ""
	}
	d := max(0, now.Sub(at))
	var age string
	switch {
	case d >= 24*time.Hour:
		age = strconv.Itoa(int(d/(24*time.Hour))) + "d"
	case d >= time.Hour:
		age = strconv.Itoa(int(d/time.Hour)) + "h"
	case d >= time.Minute:
		age = strconv.Itoa(int(d/time.Minute)) + "m"
	default:
		age = strconv.Itoa(int(d/time.Second)) + "s"
	}
	return age
}

// Each setting keeps its own provenance. A verified model does not prove a
// requested reasoning level, and the next setting does not replace a report
// from the running runtime.
func listModel(worker core.Worker, narrow bool) string {
	runtime := oneLine(worker.Runtime.Label())
	if worker.Runtime == "" {
		runtime = "Runtime?"
	}
	if narrow {
		switch worker.Runtime {
		case core.RuntimeCodex:
			runtime = "Cx"
		case core.RuntimeClaudeCode:
			runtime = "CC"
		case core.RuntimeOpenCode:
			runtime = "OC"
		case core.RuntimeCopilot:
			runtime = "CP"
		}
	}
	model := worker.EffectiveModel
	effort := ""
	if usage := worker.Usage; usage != nil && usage.VerifiedModel != "" {
		model = cmp.Or(usage.EffectiveModel, model, usage.VerifiedModel)
		if usage.VerifiedModel == model && model != "" {
			effort = usage.EffectiveEffort
		}
	}
	modelMark := "✓"
	if model == "" {
		model, modelMark = worker.Model, "~"
	}
	effortMark := "✓"
	if effort == "" {
		effort, effortMark = worker.Effort, "~"
	}
	if model == "" {
		model, modelMark = "Model?", ""
	} else if worker.Runtime == core.RuntimeCodex {
		// Prefer a short family label with the reported version still attached.
		versioned := worker
		versioned.EffectiveModel = model
		model = shortModelName(versioned).text
	} else {
		model = oneLine(model)
		if narrow && strings.Contains(model, "/") {
			model = model[strings.LastIndex(model, "/")+1:]
		}
	}
	if effort == "" {
		return runtime + " " + modelMark + model
	}
	if narrow {
		switch effort {
		case "minimal", "low", "medium", "high", "xhigh":
			effort = strings.ToUpper(effort[:1])
		}
		if effortMark == modelMark {
			effortMark = ""
		}
	}
	return runtime + " " + modelMark + model + " " + effortMark + oneLine(effort)
}
