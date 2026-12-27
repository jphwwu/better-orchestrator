package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

var errNoFailedRequest = errors.New("the worker's latest request did not fail")

// retryable reports whether the worker can run the failed request again: the
// request failed, is still the worker's latest, and the worker and its
// checkout are still there.
func (run *workerRun) retryable(request Request) bool {
	worker := run.worker
	return request.Status == failed && request.RequestID == worker.LatestRequestID &&
		!worker.Closed && !worker.WorktreeRemoved && !worker.StartupFailed
}

// failedRequestLocked returns the worker's latest request when that request
// failed.
func (s *Service) failedRequestLocked(run *workerRun) (Request, error) {
	latest, found := s.requests[run.worker.LatestRequestID]
	if !found || !run.retryable(latest.request) {
		return Request{}, errNoFailedRequest
	}

	return latest.request, nil
}

// retryOrigin is what a retry takes over from the failed request it runs
// again: its ID, the messages sent now into the requests it stopped
// (carried, before its task) and those sent into it and the runs it
// repeated (repeated, after its task).
type retryOrigin struct {
	of                string
	carried, repeated []SentNowMessage
}

// RetryFailedRequest submits the task of the worker's failed latest request
// again, as a new request in the same worker and worktree.
func (s *Service) RetryFailedRequest(workerID string) (Receipt, error) {
	return s.retry(workerID, nil)
}

// retry resubmits the failed latest request. The check that it is still the
// latest failure, and the optional change, happen in the same step that
// queues the new request, so concurrent callers cannot queue it twice.
func (s *Service) retry(workerID string, change func(*workerRun) (undo func(), err error)) (Receipt, error) {
	s.mu.Lock()
	run, err := s.workerLocked(workerID)
	if err != nil {
		s.mu.Unlock()
		return Receipt{}, err
	}

	failed, err := s.failedRequestLocked(run)
	failedID := run.worker.LatestRequestID
	s.mu.Unlock()
	if err != nil {
		return Receipt{}, err
	}

	// The retry runs the same task again, with the messages sent now into
	// the requests it stopped before it and into the failed run after it.
	origin := &retryOrigin{of: failedID, carried: failed.CarriedSentNow,
		repeated: append(slices.Clone(failed.RepeatedSentNow), withoutStepLimitRequests(failed.SentNow)...)}
	return s.submit(SubmitInput{WorkerID: workerID, Task: failed.Task}, User, origin, func(run *workerRun) (func(), error) {
		if run.worker.LatestRequestID != failedID {
			return nil, errNoFailedRequest
		}
		if change == nil {
			return nil, nil
		}

		return change(run)
	})
}

// RestartWithModel replaces the worker's model and runs the failed latest
// request again in the same worker and worktree. The backend decides how the
// worker can apply the choice.
func (s *Service) RestartWithModel(ctx context.Context, workerID string, settings codex.ModelSettings) (Receipt, error) {
	s.mu.Lock()
	run, err := s.workerLocked(workerID)
	if err != nil {
		s.mu.Unlock()
		return Receipt{}, err
	}

	if _, err := s.failedRequestLocked(run); err != nil {
		s.mu.Unlock()
		return Receipt{}, err
	}

	runtime := run.worker.Runtime.orDefault()
	if runtime == RuntimeCopilot {
		maxCredits := 0
		if run.worker.MaxCredits != nil {
			maxCredits = *run.worker.MaxCredits
		}
		if err := copilot.ExhaustedWorkerError(run.copilotCreditsForRequest(), maxCredits); err != nil {
			s.mu.Unlock()
			return Receipt{}, err
		}
	}
	s.mu.Unlock()

	change := s.runtimeModelChange(runtime)
	switch {
	case change.InSession:
		return s.restartWithPendingModel(ctx, workerID, settings)
	case change.ReopenMissingModel != "":
		return s.restartReopeningWithModel(ctx, runtime, workerID, settings, change.ReopenMissingModel)
	default:
		return Receipt{}, fmt.Errorf("the model cannot be changed for %s", runtime.Label())
	}
}

func (s *Service) restartWithPendingModel(ctx context.Context, workerID string, settings codex.ModelSettings) (Receipt, error) {
	pending, err := s.queueWorkerModel(ctx, workerID, settings)
	if err != nil {
		return Receipt{}, err
	}

	receipt, err := s.RetryFailedRequest(workerID)
	if err != nil {
		// A refused restart leaves no queued model choice behind.
		s.mu.Lock()
		defer s.mu.Unlock()
		if run, found := s.workerLocked(workerID); found == nil && run.worker.PendingModelSettings == pending {
			cleared := run.worker
			cleared.PendingModelSettings = nil
			err = errors.Join(err, s.saveWorkerModelLocked(run, cleared))
		}
	}

	return receipt, err
}

// restartReopeningWithModel retries a failed request on another model, which
// the worker's next session opens with.
func (s *Service) restartReopeningWithModel(ctx context.Context, runtime Runtime, workerID string, settings codex.ModelSettings, missingModel string) (Receipt, error) {
	if strings.TrimSpace(settings.Model) == "" {
		return Receipt{}, errors.New(missingModel)
	}

	var effort *string
	if settings.Effort != "" {
		effort = &settings.Effort
	}
	if _, err := s.startModelSettings(runtime, settings.Model, effort); err != nil {
		return Receipt{}, err
	}
	if err := s.checkRestartCatalog(ctx, runtime, settings); err != nil {
		return Receipt{}, err
	}

	return s.retry(workerID, func(run *workerRun) (func(), error) {
		if run.active != nil || len(run.queue) != 0 {
			return nil, errors.New("the worker is busy")
		}

		// The effort variants belong to a model, so the new choice replaces both.
		previous := run.worker.ModelSettings
		changed := run.worker
		changed.ModelSettings = settings
		if err := s.saveWorkerModelLocked(run, changed); err != nil {
			return nil, err
		}

		run.reopenSession = true
		return func() {
			// Keep the earlier choice when the new request was not accepted.
			restored := run.worker
			restored.ModelSettings = previous
			run.reopenSession = false
			if err := s.saveWorkerModelLocked(run, restored); err != nil {
				log.Printf("restore model settings of worker %s: %v", run.worker.ID, err)
			}
		}, nil
	})
}

// checkRestartCatalog checks settings for an adapter that needs a preflight
// before the service cancels or retries a request.
func (s *Service) checkRestartCatalog(ctx context.Context, runtime Runtime, settings worker.ModelSettings) error {
	if settings.Model == "" || !s.runtimeModelChecks(runtime).BeforeRestart {
		return nil
	}
	backend, err := s.backendFor(runtime)
	if err != nil {
		return err
	}
	validator, ok := backend.(worker.ModelValidator)
	if !ok {
		return nil
	}

	// A fresh folder, as for a reviewer's model: Copilot needs a directory
	// for its session and sees nothing of the repository.
	dir, err := os.MkdirTemp(s.stateDir, ".restart-model-")
	if err != nil {
		return fmt.Errorf("create the model check directory: %w", err)
	}
	defer os.RemoveAll(dir)
	checkout, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolve the model check directory: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, worker.StartupTimeout)
	defer cancel()
	return validator.ValidateModel(ctx, checkout, s.stateDirectories(), settings)
}

// takeSessionReopen reports whether a model change asks the worker to open its
// session again before the next request, and clears the flag.
func (s *Service) takeSessionReopen(run *workerRun) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	reopen := run.reopenSession
	run.reopenSession = false
	if reopen {
		run.resumeStoredSession = false
	}
	return reopen
}
