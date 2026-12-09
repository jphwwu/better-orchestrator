package core

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"

	"github.com/jphwwu/better-orchestrator/internal/codex"
)

type TokenCounts struct {
	TotalTokens           int64 `json:"total_tokens"`
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens,omitempty"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
}

type WorkerUsage struct {
	Latest          *TokenCounts `json:"latest,omitempty"`
	Total           TokenCounts  `json:"total"`
	ContextWindow   int64        `json:"context_window,omitempty"`
	ContextPercent  *float64     `json:"context_percent,omitempty"`
	RequestedModel  string       `json:"requested_model,omitempty"`
	EffectiveModel  string       `json:"effective_model,omitempty"`
	EffectiveEffort string       `json:"effective_effort,omitempty"`
	VerifiedModel   string       `json:"verified_model,omitempty"`
	// TokensNotReported is set while the runtime has reported no token
	// counts, so a total of 0 does not read as a request that used none.
	TokensNotReported bool `json:"tokens_not_reported,omitempty"`
}

func (s *Service) recordWorkerUsage(run *workerRun, update codex.UsageUpdate) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.recordWorkerUsageLocked(run, update)
}

func (s *Service) recordWorkerUsageLocked(run *workerRun, update codex.UsageUpdate) {
	var usage WorkerUsage
	current := run.worker.Usage
	if current != nil {
		usage = *current
	}

	if update.EffectiveModel != "" {
		usage.RequestedModel = update.RequestedModel
		usage.EffectiveModel = update.EffectiveModel
		usage.EffectiveEffort = update.EffectiveEffort
		usage.VerifiedModel = update.VerifiedModel
	}

	if update.Latest != nil {
		latest := TokenCounts(*update.Latest)
		usage.Latest = &latest
		usage.Total = TokenCounts(codex.TokenCounts(usage.Total).Add(update.Increase))
		usage.ContextWindow = max(update.ContextWindow, 0)
		usage.ContextPercent = nil
		if usage.ContextWindow > 0 {
			percent := 100 * float64(latest.TotalTokens) / float64(usage.ContextWindow)
			usage.ContextPercent = &percent
		}
	}

	if current != nil && update.Latest == nil &&
		current.RequestedModel == usage.RequestedModel && current.EffectiveModel == usage.EffectiveModel &&
		current.EffectiveEffort == usage.EffectiveEffort && current.VerifiedModel == usage.VerifiedModel {
		return
	}

	run.worker.Usage = &usage
	if err := s.writeState(workerUsageFilename(run.worker.ID), usage); err != nil {
		log.Printf("record usage for worker %s: %v", run.worker.ID, err)
	}
}

func (s *Service) restoreWorkerUsage(worker *Worker) error {
	file := filepath.Join(s.stateDir, workerUsageFilename(worker.ID))
	if info, err := os.Lstat(file); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return err
	} else if !info.Mode().IsRegular() {
		return errors.New("worker usage is not a regular state file")
	}

	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}

	var usage WorkerUsage
	if err := json.Unmarshal(data, &usage); err != nil {
		return err
	}

	worker.Usage = &usage
	return nil
}

func workerUsageFilename(workerID string) string {
	return filepath.Base(workerID) + "-usage.json"
}

func (u *WorkerUsage) snapshot() *WorkerUsage {
	if u == nil {
		return nil
	}

	copy := *u
	copy.TokensNotReported = copy.Latest == nil
	if copy.Latest != nil {
		latest := *copy.Latest
		copy.Latest = &latest
	}

	if copy.ContextPercent != nil {
		percent := *copy.ContextPercent
		copy.ContextPercent = &percent
	}

	return &copy
}
