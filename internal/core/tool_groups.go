package core

import (
	"log"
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

	activity string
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

func (s *Service) recordToolUpdate(run *workerRun, request *requestRun, update runtime.ToolUpdate, tested RequestRevision) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.active != request {
		return
	}

	update.Activity = request.output.Text(update.Activity)
	if update.ItemID == "" {
		if !request.isCanceled() && update.Activity != "" {
			s.showActivityLocked(run, update.Activity)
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

	wasRunning, previousOutput := group.foregroundRunning(), group.Output
	if update.Kind == "exec" {
		// OpenCode can supply the shell input after its initial tool_call.
		group.Kind = update.Kind
	}
	group.Background = group.Background || update.Background
	if update.MCPServer != "" {
		group.MCPServer = update.MCPServer
	}
	if update.Refusal != "" {
		group.Refusal = request.output.Text(update.Refusal)
	}

	if update.Activity != "" {
		group.activity = update.Activity
	}

	// A sparse OpenCode update can carry a display title without shell input.
	if update.Call != "" && (group.Kind != "exec" || update.Kind == "exec") {
		group.Call = request.output.Text(update.Call)
		group.FullCommand = request.output.Text(update.FullCommand)
	}

	if update.Status != "" {
		group.Status = update.Status
		group.ExitCode = update.ExitCode
		group.TestedRevision = tested
	}

	done := update.Status != "" && update.Status != "running" && request.request.Status != canceling
	group.Output = request.output.append(outputItem{turn: update.TurnID, item: update.ItemID}, group.Output, update.Output, update.Delta, done)
	running := group.foregroundRunning()
	if wasRunning != running || running && (update.Delta != "" || group.Output != previousOutput) {
		s.advanceToolProgressLocked(request)
	}
	if !request.isCanceled() {
		s.showActivityLocked(run, group.activity)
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
