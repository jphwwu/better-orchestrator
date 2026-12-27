package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
)

var (
	errRunScopeChanged = errors.New("worker no longer belongs to this run of your conversation")
	errWorkerClosed    = errors.New("worker was closed")
)

type runSubmitTarget struct {
	expectedRequest string
	scope           runScope
	closed          bool
}

// checkLocked records whether the worker was closed when we tried to send.
func (target *runSubmitTarget) checkLocked(worker Worker) error {
	if !target.scope.includesSubmitWorker(worker) {
		return errRunScopeChanged
	}
	if target.expectedRequest != "" && worker.LatestRequestID != target.expectedRequest {
		return errors.New("request changed, inspect the latest result before submitting")
	}
	target.closed = worker.Closed
	return nil
}

func (s *Service) runSubmitWorkerLocked(id string, target *runSubmitTarget) (*workerRun, error) {
	run, err := s.workerLocked(id)
	if err != nil {
		// A worker closed during startup leaves the addressable list when
		// startup finishes. The failed start still records its closure.
		if failed := s.failedStarts[id]; failed.Closed && target.scope.includesSubmitWorker(failed) {
			target.closed = true
			return nil, errWorkerClosed
		}
		return nil, err
	}
	return run, target.checkLocked(run.worker)
}

// RunSubmitResult is the outcome of addressing a run. Error describes a
// refusal of the run itself; individual refusals are in Entries.
type RunSubmitResult struct {
	RunLabel      string           `json:"run_label"`
	ClosedWorkers int              `json:"closed_workers"`
	Entries       []RunSubmitEntry `json:"entries"`
	Error         string           `json:"error,omitempty"`
}

type RunSubmitEntry struct {
	WorkerID string   `json:"worker_id"`
	Receipt  *Receipt `json:"receipt,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// SubmitRun uses the caller's ownership from the shared service connection.
// In a private service every worker already belongs to that session.
func (s *Service) SubmitRun(ctx context.Context, input SubmitInput, private bool) (RunSubmitResult, error) {
	input.RunLabel = workerLabel(input.RunLabel)
	switch {
	case input.WorkerID != "":
		return RunSubmitResult{}, errors.New("worker_id and run_label exclude each other")
	case input.RunLabel == "":
		return RunSubmitResult{}, errors.New("run_label is required")
	case !private && input.WorkerOwner.OwnerID == "":
		return RunSubmitResult{}, errors.New("submitting to a run requires a conversation ID (CODEX_THREAD_ID or CLAUDE_CODE_SESSION_ID)")
	case strings.TrimSpace(input.Task) == "":
		return RunSubmitResult{}, errors.New("task is required")
	}

	scope := runScope{owner: input.WorkerOwner.OwnerID, private: private, label: input.RunLabel}
	result := RunSubmitResult{RunLabel: input.RunLabel}
	var targets []string
	s.mu.Lock()
	for _, run := range s.workers {
		worker := run.worker
		if scope.includesSubmitWorker(worker) {
			targets = append(targets, worker.ID)
		}
	}
	for _, worker := range s.failedStarts {
		if worker.Closed && scope.includesSubmitWorker(worker) {
			result.ClosedWorkers++
		}
	}
	s.mu.Unlock()

	submissionID := input.SubmissionID
	input.RunLabel = ""
	result.Entries = make([]RunSubmitEntry, 0, len(targets))
	for _, id := range targets {
		if err := s.waitContextError(ctx); err != nil {
			return RunSubmitResult{}, err
		}
		input.WorkerID = id
		if submissionID != "" {
			// A persisted single-worker receipt also makes a retry safe
			// after the client disconnects or the service restarts.
			key := fmt.Sprintf("%q %q %q %q", scope.owner, scope.label, id, submissionID)
			input.SubmissionID = fmt.Sprintf("run:%x", sha256.Sum256([]byte(key)))
		}
		entry := RunSubmitEntry{WorkerID: id}
		target := runSubmitTarget{scope: scope}
		receipt, err := s.submitScoped(ctx, input, Coordinator, nil, nil, &target)
		if target.closed {
			result.ClosedWorkers++
		}
		if err != nil {
			if canceled := s.waitContextError(ctx); canceled != nil {
				return RunSubmitResult{}, canceled
			}
			if target.closed && !errors.Is(err, ErrSendNowUnknown) {
				continue
			}
			entry.Error = err.Error()
		} else {
			entry.Receipt = &receipt
		}
		result.Entries = append(result.Entries, entry)
	}
	if len(result.Entries) == 0 {
		result.Error = fmt.Sprintf("no open worker in run %q (%d closed)", scope.label, result.ClosedWorkers)
	}
	return result, nil
}

func (scope runScope) includesSubmitWorker(worker Worker) bool {
	return worker.ReviewOf == "" && worker.RunLabel == scope.label && (scope.private || worker.OwnerID == scope.owner)
}
