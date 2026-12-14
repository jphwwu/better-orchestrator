package core

import (
	"errors"
	"fmt"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const minimumCopilotCredits = 30

func validateMaxCredits(runtime Runtime, cap *int) error {
	if cap == nil {
		return nil
	}
	if runtime != RuntimeCopilot {
		return errors.New("max_credits applies only to Copilot CLI workers")
	}
	if *cap < minimumCopilotCredits {
		return fmt.Errorf("Copilot CLI max_credits minimum is %d", minimumCopilotCredits)
	}
	return nil
}

// CreditCapStatus is the current Copilot session's use against its soft cap.
type CreditCapStatus struct {
	MaxCredits  int                `json:"max_credits"`
	UsedNanoAIU *int64             `json:"used_nano_aiu,omitempty"`
	State       worker.CreditState `json:"state"`
	Exhausted   bool               `json:"exhausted,omitempty"`
	Summary     string             `json:"summary"`
}

func (w Worker) creditCapStatus() *CreditCapStatus {
	if w.MaxCredits == nil {
		return nil
	}
	sessionID := w.NativeSessionID
	if n := len(w.AbandonedSessionIDs); n != 0 {
		// Copilot can run a newer session while keeping the older one
		// to try loading again after the next service restart.
		sessionID = w.AbandonedSessionIDs[n-1]
	}
	state := w.copilotSessionCredits[sessionID]
	status := &CreditCapStatus{MaxCredits: *w.MaxCredits, State: state.State, Exhausted: state.Exhausted != ""}
	if status.State == "" || state.Gap && status.State != worker.CreditsUnavailable {
		status.State = worker.CreditsPartial
	}
	if state.LastNanoAIU != nil && (status.State == worker.CreditsExact ||
		status.State == worker.CreditsPartial && *state.LastNanoAIU > 0) {
		status.UsedNanoAIU = clonePtr(state.LastNanoAIU)
	}
	if status.UsedNanoAIU == nil {
		status.Summary = fmt.Sprintf("credits used (%s) · cap %d", status.State, status.MaxCredits)
	} else {
		status.Summary = fmt.Sprintf("%s/%d credits used", worker.FormatCredits(*status.UsedNanoAIU), status.MaxCredits)
		if status.State != worker.CreditsExact {
			status.Summary += " (" + string(status.State) + ")"
		}
	}
	if status.Exhausted {
		status.Summary += " · cap reached"
	}
	return status
}

func (s *Service) recordCopilotCredits(run *workerRun, request *requestRun, sessionID string, state worker.SessionCredits, usage worker.RequestUsage) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	nextWorker := run.worker
	owned := nextWorker.ownedSessions()
	sessions := make(map[string]worker.SessionCredits, len(owned))
	for _, id := range owned {
		if previous, ok := nextWorker.copilotSessionCredits[id]; ok {
			sessions[id] = previous
		}
	}
	sessions[sessionID] = state
	nextWorker.copilotSessionCredits = sessions
	nextRequest := request.request
	if usage.Credits != nil {
		nextRequest.Cost = nextRequest.Cost.clone()
		if nextRequest.Cost == nil {
			nextRequest.Cost = &CostRecord{}
		}
		nextRequest.Cost.add(RuntimeCopilot, usage)
	}
	if err := s.writeRecord(nextWorker, nextRequest); err != nil {
		return fmt.Errorf("record Copilot CLI credits: %w", err)
	}
	run.worker, request.request = nextWorker, nextRequest
	return nil
}
