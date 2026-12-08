package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
)

func requestModelChange(input SubmitInput, sender Sender) (codex.ModelSettings, error) {
	var settings codex.ModelSettings
	if input.Model == nil && input.Effort == nil {
		return settings, nil
	}

	if sender != Coordinator {
		return settings, errors.New("only the coordinating agent can attach model settings to a request")
	}

	if input.Model != nil {
		if strings.TrimSpace(*input.Model) == "" {
			return settings, errors.New("model must not be empty")
		}

		settings.Model = *input.Model
	}

	if input.Effort != nil {
		if strings.TrimSpace(*input.Effort) == "" {
			return settings, errors.New("reasoning effort must not be empty")
		}

		settings.Effort = *input.Effort
	}

	return settings, nil
}

// sameModelSettings reports whether every value a request names equals the
// worker's own. A value the request leaves out names nothing.
func sameModelSettings(requested, current codex.ModelSettings) bool {
	return (requested.Model == "" || requested.Model == current.Model) &&
		(requested.Effort == "" || requested.Effort == current.Effort)
}

type workerModelChange struct {
	settings codex.ModelSettings
	verify   func(codex.ModelSettings) error
	pending  *codex.ModelSettings
}

func (s *Service) workerModelChange(run *workerRun, request *requestRun) (codex.ModelSettings, workerModelChange) {
	s.mu.Lock()
	pending := run.worker.PendingModelSettings
	current := run.worker.ModelSettings
	s.mu.Unlock()

	var prepared workerModelChange
	change := request.modelChange
	if change == (codex.ModelSettings{}) {
		if pending == nil {
			return current, prepared
		}

		change = *pending
		prepared.pending = pending
	}

	prepared.settings = change
	prepared.verify = func(verified codex.ModelSettings) error {
		s.mu.Lock()
		defer s.mu.Unlock()

		worker := run.worker
		worker.ModelSettings = verified
		if worker.PendingModelSettings == pending {
			worker.PendingModelSettings = nil
		}

		return s.saveWorkerModelLocked(run, worker)
	}
	return current, prepared
}

func (s *Service) discardRejectedModelChange(run *workerRun, pending *codex.ModelSettings, err error) error {
	if pending == nil || !errors.Is(err, codex.ErrModelChangeRejected) {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	worker := run.worker
	if worker.PendingModelSettings != pending {
		return err
	}

	worker.PendingModelSettings = nil
	return errors.Join(err, s.saveWorkerModelLocked(run, worker))
}

func (s *Service) saveWorkerModelLocked(run *workerRun, worker Worker) error {
	// Recovery takes worker state from its newest request, which may still be queued.
	latest := s.requests[worker.LatestRequestID]
	if err := s.persist(worker, latest.request); err != nil {
		return fmt.Errorf("record worker model settings: %w", err)
	}

	run.worker = worker
	return nil
}

type WorkerModelCatalog struct {
	Options []codex.ModelOption  `json:"options"`
	Current codex.ModelSettings  `json:"current"`
	Pending *codex.ModelSettings `json:"pending,omitempty"`
}

func (s *Service) WorkerModelOptions(ctx context.Context, workerID string) (WorkerModelCatalog, error) {
	s.mu.Lock()
	run, err := s.workerLocked(workerID)
	if err != nil {
		s.mu.Unlock()
		return WorkerModelCatalog{}, err
	}

	if run.worker.Runtime.orDefault() != RuntimeCodex {
		s.mu.Unlock()
		return WorkerModelCatalog{}, fmt.Errorf("the model picker is unavailable for %s", run.worker.Runtime.Label())
	}

	repository := run.worker.Repository
	if run.worker.Worktree != nil && !run.worker.WorktreeRemoved {
		repository = run.worker.Worktree.Path
	}
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	options, err := codex.ModelOptions(ctx, s.binary, repository)
	if err != nil {
		return WorkerModelCatalog{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	current := run.worker.ModelSettings
	if usage := run.worker.Usage; usage != nil && usage.VerifiedModel != "" {
		current = codex.ModelSettings{Model: usage.VerifiedModel, Effort: usage.EffectiveEffort}
	}

	return WorkerModelCatalog{
		Options: options, Current: current, Pending: run.worker.PendingModelSettings,
	}, nil
}

func (s *Service) QueueWorkerModel(ctx context.Context, workerID string, settings codex.ModelSettings) error {
	catalog, err := s.WorkerModelOptions(ctx, workerID)
	if err != nil {
		return err
	}

	index := slices.IndexFunc(catalog.Options, func(option codex.ModelOption) bool { return option.Model == settings.Model })
	if index < 0 || !catalog.Options[index].Supports(settings.Effort) {
		return fmt.Errorf("unsupported model %q or reasoning effort %q", settings.Model, settings.Effort)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.context.Err(); err != nil {
		return err
	}

	run, err := s.workerLocked(workerID)
	if err != nil {
		return err
	}

	if run.worker.WorktreeRemoved {
		return errors.New("worker worktree was removed")
	}

	worker := run.worker
	worker.PendingModelSettings = &settings
	return s.saveWorkerModelLocked(run, worker)
}
