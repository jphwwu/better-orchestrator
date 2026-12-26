package core

import "slices"

// What a wait for a run returned for (woke_for).
const (
	WokeForQuestion      = "question"
	WokeForStall         = "stall"
	WokeForProgressCheck = "progress_check"
	WokeForRateLimit     = "rate_limit"
	WokeForFailure       = "failure"
	WokeForEvent         = "event"
	WokeForQuiescent     = "quiescent"
	WokeForTimeout       = "timeout"
	WokeForRepeat        = "repeat"
)

// runEventFinished is a new finished request of a run that is no failure: it
// wakes a wait without until_quiescent only.
const runEventFinished = "finished"

// wakeNow are the new events that end a wait for a run at once, most urgent
// first. Everything else waits for quiescence or, without until_quiescent,
// for the debounce.
var wakeNow = []string{WokeForQuestion, WokeForStall, WokeForRateLimit, WokeForFailure, WokeForProgressCheck}

// What keeps a worker of a run busy (RunBusy.Reasons).
const (
	busyWorking       = "working"
	busyQuestion      = "question"
	busyStalled       = "stalled"
	busyProgressCheck = "progress_check"
	busyApproval      = "approval"
	busyRateLimited   = "rate_limited"
	busyQueued        = "queued"
	busyCorrection    = "correction"
	busyReview        = "review"
)

// runWorkerState is one worker of a run as the quiescence function reads it.
type runWorkerState struct {
	WorkerID   string
	WorkerName string
	RequestID  string
	Closed     bool
	// Working is set while the worker runs a request, a review or a
	// verification, starts, or hands its request to a restart. Question,
	// Stalled, Approval and RateLimited say what that request waits for.
	Working       bool
	Question      bool
	Stalled       bool
	Approval      bool
	RateLimited   bool
	ProgressCheck bool
	// Queued is set while a follow-up waits behind the running request;
	// Correction while a correction round or hold of the worker's loop is
	// pending; ReviewPending while the review or verification of its latest
	// request has not ended.
	Queued        bool
	Correction    bool
	ReviewPending bool
}

// runState is a run as the quiescence function reads it: its workers, and
// the kinds of the new events no wait returned to the owner yet (a question,
// stall, rate limit, failure or finished request).
type runState struct {
	Workers []runWorkerState
	Events  []string
}

// RunBusy names a worker that keeps a run from being quiescent, and why.
type RunBusy struct {
	WorkerID   string   `json:"worker_id"`
	WorkerName string   `json:"worker_name,omitempty"`
	RequestID  string   `json:"request_id,omitempty"`
	Reasons    []string `json:"reasons"`
}

// runVerdict is what the quiescence function decides: wake now for a new
// question, stall, rate limit or failure (Wake), the run is quiet, or keep
// waiting. Busy names what keeps the run working.
type runVerdict struct {
	Wake  string
	Quiet bool
	Busy  []RunBusy
}

// quiescence decides over a run's state (glossary: Quiescent run). A run is
// quiet when none of its workers works, has a queued follow-up, a pending
// correction round or hold, or a review that has not ended; closed workers
// never keep it busy. A new question, stall, rate limit or failure wakes
// the wait at once, whatever the run does. A confirmed question, stall or
// approval wakes nothing but keeps the run busy.
func quiescence(state runState) runVerdict {
	var verdict runVerdict
	for _, kind := range wakeNow {
		if slices.Contains(state.Events, kind) {
			verdict.Wake = kind
			break
		}
	}

	for _, worker := range state.Workers {
		if reasons := worker.busyReasons(); len(reasons) != 0 {
			verdict.Busy = append(verdict.Busy, RunBusy{WorkerID: worker.WorkerID, WorkerName: worker.WorkerName, RequestID: worker.RequestID, Reasons: reasons})
		}
	}
	verdict.Quiet = len(verdict.Busy) == 0

	return verdict
}

func (w runWorkerState) busyReasons() []string {
	if w.Closed {
		return nil
	}

	var reasons []string
	if w.Working {
		switch {
		case w.Question:
			reasons = append(reasons, busyQuestion)
		case w.Stalled:
			reasons = append(reasons, busyStalled)
		case w.Approval:
			reasons = append(reasons, busyApproval)
		case w.RateLimited:
			reasons = append(reasons, busyRateLimited)
		case w.ProgressCheck:
			reasons = append(reasons, busyProgressCheck)
		default:
			reasons = append(reasons, busyWorking)
		}
	}
	if w.Queued {
		reasons = append(reasons, busyQueued)
	}
	if w.Correction {
		reasons = append(reasons, busyCorrection)
	}
	if w.ReviewPending {
		reasons = append(reasons, busyReview)
	}
	return reasons
}
