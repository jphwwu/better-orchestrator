package core

import (
	"errors"
	"fmt"
	"maps"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const minimumCopilotCredits = 30

// copilotCreditsForRequest is called with the service lock held. An unsaved
// cap can block work in this process without claiming it was saved.
func (run *workerRun) copilotCreditsForRequest() map[string]worker.SessionCredits {
	sessions := run.worker.copilotSessionCredits
	if len(run.unsavedCopilotCap) == 0 {
		return sessions
	}
	all := make(map[string]worker.SessionCredits, len(sessions)+len(run.unsavedCopilotCap))
	maps.Copy(all, sessions)
	maps.Copy(all, run.unsavedCopilotCap)
	return all
}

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
	if state.Exhausted == "" {
		for _, session := range w.copilotSessionCredits {
			if session.Exhausted != "" {
				state = session
				break
			}
		}
	}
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
