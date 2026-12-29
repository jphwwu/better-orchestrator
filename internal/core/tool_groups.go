package core

import (
	"log"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

type ToolGroup struct {
	TurnID      string    `json:"turn_id"`
	ItemID      string    `json:"item_id"`
	Kind        string    `json:"kind"`
	FullCommand string    `json:"full_command,omitempty"`
	Call        string    `json:"call,omitempty"`
	Output      string    `json:"output,omitempty"`
	Status      string    `json:"status"`
	ExitCode    *int      `json:"exit_code,omitempty"`
	StartedAt   time.Time `json:"started_at,omitzero"`
	// MCPServer names the MCP server a tool call went to, when the runtime
	// names it on the step (Codex and Claude Code do).
	MCPServer string `json:"mcp_server,omitempty"`

	// Refusal is why the runtime refused an exec step without asking the
	// user. Request.snapshot turns it into OutcomeReason.
	Refusal string `json:"refusal,omitempty"`
	// Outcome and OutcomeReason say what became of an exec step (see
	// resolveOutcome). Request.snapshot sets them, so they are never stored;
	// the tags are for the API that serves the snapshot.
	Outcome       Outcome `json:"outcome,omitempty"`
	OutcomeReason string  `json:"outcome_reason,omitempty"`

	// TestDiagnostic is supplied in the live TUI projection so a folded
	// step can show uncertain test evidence without its raw output.
	TestDiagnostic *StepFailure `json:"test_diagnostic,omitempty"`

	Background     bool            `json:"background,omitempty"`
	TestedRevision RequestRevision `json:"tested_revision,omitzero"`

	activity   string
	activityAt time.Time
}

func (g ToolGroup) shellCommand() string {
	if g.FullCommand != "" {
		return shellCommand(g.Kind, g.FullCommand)
	}
	return shellCommand(g.Kind, g.Call)
}

func (g ToolGroup) shellFailed() bool {
	return g.Outcome == OutcomeFailed || g.Kind == "bash" &&
		(g.Status == failed || g.Status == completed && g.ExitCode != nil && *g.ExitCode != 0)
}

func (g ToolGroup) ended() bool {
	return g.Status != "" && g.Status != toolRunning
}

func (g ToolGroup) foregroundTest() bool {
	return g.foregroundRunning() && (g.Kind == "exec" || g.Kind == "bash") && identifyTestCommand(g.shellCommand()).identified
}

func (r Request) latestForegroundTest() *ToolGroup {
	var latest *ToolGroup
	for i := range r.ToolGroups {
		group := &r.ToolGroups[i]
		if !group.StartedAt.IsZero() && (latest == nil || group.StartedAt.After(latest.StartedAt)) && group.foregroundTest() {
			latest = group
		}
	}
	return latest
}

func (r Request) toolActivity(group ToolGroup) string {
	if group.Status == "" {
		return ""
	}
	if group.Status == toolRunning && group.activity != "" && group.activity != working {
		return group.activity
	}

	detail := strings.TrimPrefix(group.activity, "Running ")
	if detail == "" || detail == working {
		detail = group.Kind
		if (group.Kind == "exec" || group.Kind == "bash") && group.Call != "" {
			detail = group.Call
		}
	}
	if group.Status == toolRunning {
		return "Running " + detail
	}
	outcome, _ := r.resolveOutcome(group)
	label := "Finished"
	switch {
	case outcome == OutcomeDeniedByUser:
		label = "Denied"
	case outcome == OutcomeRefusedByPolicy || group.Status == "declined":
		label = "Refused"
	case outcome == OutcomeFailed || group.Status == failed || group.Status == completed && group.ExitCode != nil && *group.ExitCode != 0:
		label = "Failed"
	case group.Status == canceled:
		label = "Canceled"
	case group.Status == interrupted:
		label = "Interrupted"
	}
	return label + ": " + detail
}

// Keep an open foreground tool visible while parallel tools come and go.
// Prefer a test so the activity agrees with the running-test clock.
func (r Request) visibleTool(changed ToolGroup) ToolGroup {
	if test := r.latestForegroundTest(); test != nil {
		return *test
	}
	for i := len(r.ToolGroups) - 1; i >= 0; i-- {
		group := r.ToolGroups[i]
		if group.foregroundRunning() && !group.activityAt.IsZero() {
			return group
		}
	}
	return changed
}

func (s *Service) recordToolUpdate(run *workerRun, request *requestRun, update runtime.ToolUpdate, tested RequestRevision) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.active != request {
		return
	}

	update.Activity = request.output.Text(update.Activity)
	if update.ItemID == "" {
		if !request.isCanceled() && update.Activity != "" {
			s.showActivityLocked(run, update.Activity, time.Time{})
		}
		return
	}

	groups := &request.request.ToolGroups
	var group *ToolGroup
	added := false
	for i := range *groups {
		candidate := &(*groups)[i]
		if candidate.TurnID == update.TurnID && candidate.ItemID == update.ItemID {
			group = candidate
			break
		}
	}

	if group == nil {
		if update.Kind == "" {
			return
		}

		*groups = append(*groups, ToolGroup{
			TurnID: update.TurnID, ItemID: update.ItemID, Kind: update.Kind, StartedAt: time.Now().UTC(),
		})
		group = &(*groups)[len(*groups)-1]
		added = true
	}

	previous := *group
	// A runtime can reuse an item ID for a different command in this turn.
	// A repeated start of the same command can also arrive after its end.
	if previous.ended() && update.Status == toolRunning && update.Kind == "exec" && update.Call != "" &&
		(previous.Call != request.output.Text(update.Call) || previous.FullCommand != request.output.Text(update.FullCommand)) {
		*group = ToolGroup{TurnID: update.TurnID, ItemID: update.ItemID, Kind: update.Kind, StartedAt: time.Now().UTC()}
	}
	// Late output or an old start can carry a title for a settled tool.
	// Keep its end and only merge new status evidence from terminal updates.
	updateMetadata := !group.ended() || update.Status != "" && update.Status != toolRunning
	if updateMetadata && update.Kind == "exec" {
		// OpenCode can supply the shell input after its initial tool_call.
		group.Kind = update.Kind
	}
	group.Background = group.Background || updateMetadata && update.Background
	if update.MCPServer != "" {
		group.MCPServer = update.MCPServer
	}
	if update.Refusal != "" {
		group.Refusal = request.output.Text(update.Refusal)
	}

	if update.Activity != "" && !group.ended() &&
		(update.Status == toolRunning || update.Status == "" || group.activity == "" || group.activity == working) {
		group.activity = update.Activity
	}

	// A sparse OpenCode update can carry a display title without shell input.
	if updateMetadata && update.Call != "" && (group.Kind != "exec" || update.Kind == "exec") {
		group.Call = request.output.Text(update.Call)
		group.FullCommand = request.output.Text(update.FullCommand)
	}

	if updateMetadata && update.Status != "" {
		if update.Status != previous.Status || update.ExitCode != nil {
			group.ExitCode = update.ExitCode
		}
		// Only the observation for this event can establish a tested revision.
		group.TestedRevision = tested
		group.Status = update.Status
	}

	done := update.Status != "" && update.Status != toolRunning && request.request.Status != canceling
	group.Output = request.output.append(outputItem{turn: update.TurnID, item: update.ItemID}, group.Output, update.Output, update.Delta, done)
	running := group.foregroundRunning()
	if previous.foregroundRunning() != running || running && (update.Delta != "" || group.Output != previous.Output) {
		s.advanceToolProgressLocked(request)
	}
	if !request.isCanceled() {
		activity := request.request.toolActivity(*group)
		activityChanged := activity != "" && (activity != request.request.toolActivity(previous) || previous.Status != group.Status ||
			running && (previous.Call != group.Call || previous.FullCommand != group.FullCommand) ||
			previous.foregroundRunning() != running)
		if activityChanged {
			group.activityAt = s.currentTime()
		}
		if activityChanged || running && group.Output != previous.Output {
			visible := request.request.visibleTool(*group)
			s.showActivityLocked(run, request.request.toolActivity(visible), visible.activityAt)
		}
	}
	// Last: the step limit can add a step, which moves group.
	if added {
		s.noteStepLocked(run, request)
	}

	if update.Status != "" {
		s.persistProgress(request)
		return
	}

	s.scheduleProgressSave(run, request)
}

func (s *Service) scheduleWorkerProgressSave(run *workerRun, request *requestRun) {
	request.workerProgressPending = true
	s.scheduleProgressSave(run, request)
}

func (s *Service) scheduleProgressSave(run *workerRun, request *requestRun) {
	// Coalesce output chunks while still recording the last chunk if the tool stalls.
	if request.progressTimer == nil {
		const progressInterval = 250 * time.Millisecond
		request.progressTimer = time.AfterFunc(progressInterval, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			request.progressTimer = nil
			if run.active == request {
				s.persistProgress(request)
			}
		})
	}
}

func (s *Service) persistProgress(request *requestRun) {
	var err error
	if request.workerProgressPending {
		// Read the current worker under the lock. A follow-up may have
		// transferred ownership since the runtime reported the change.
		err = s.writeRecord(s.requestWorkerLocked(request.request), request.request)
		request.workerProgressPending = err != nil
	} else {
		err = s.checkpoint(&request.request)
	}
	if err != nil {
		log.Printf("record progress for %s: %v", request.request.RequestID, err)
	}
}
