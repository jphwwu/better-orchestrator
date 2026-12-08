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

	// Refusal is why the runtime refused an exec step without asking the
	// user. Request.snapshot turns it into OutcomeReason.
	Refusal string `json:"refusal,omitempty"`
	// Outcome and OutcomeReason say what became of an exec step (see
	// resolveOutcome). Request.snapshot sets them, so they are never stored;
	// the tags are for the API that serves the snapshot.
	Outcome       Outcome `json:"outcome,omitempty"`
	OutcomeReason string  `json:"outcome_reason,omitempty"`

	Background     bool            `json:"background,omitempty"`
	TestedRevision RequestRevision `json:"tested_revision,omitzero"`

	activity string
}

func (s *Service) recordToolUpdate(run *workerRun, request *requestRun, update runtime.ToolUpdate, tested RequestRevision) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.active != request {
		return
	}

	if update.ItemID == "" {
		if !request.isCanceled() && update.Activity != "" {
			run.worker.LatestActivity = update.Activity
		}
		return
	}

	groups := &request.request.ToolGroups
	var group *ToolGroup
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
	}

	if update.Kind == "exec" {
		// OpenCode can supply the shell input after its initial tool_call.
		group.Kind = update.Kind
	}
	group.Background = group.Background || update.Background
	if update.Refusal != "" {
		group.Refusal = update.Refusal
	}

	if update.Activity != "" {
		group.activity = update.Activity
	}

	// A sparse OpenCode update can carry a display title without shell input.
	if update.Call != "" && (group.Kind != "exec" || update.Kind == "exec") {
		group.Call = update.Call
		group.FullCommand = update.FullCommand
	}

	if update.Status != "" {
		group.Status = update.Status
		group.ExitCode = update.ExitCode
		group.TestedRevision = tested
	}

	if update.Output != nil {
		group.Output = *update.Output
	}

	group.Output += update.Delta
	if !request.isCanceled() {
		run.worker.LatestActivity = group.activity
	}

	if update.Status != "" {
		s.persistProgress(run, request)
		return
	}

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
				s.persistProgress(run, request)
			}
		})
	}
}

func (s *Service) persistProgress(run *workerRun, request *requestRun) {
	if err := s.persist(run.worker, request.request); err != nil {
		log.Printf("record progress for %s: %v", request.request.RequestID, err)
	}
}
