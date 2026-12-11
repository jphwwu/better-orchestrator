package core

import (
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// DefaultPlanLimitsRefresh is how often a service asks an open Codex session
// for the account's plan limits again.
const DefaultPlanLimitsRefresh = 5 * time.Minute

// planLimitsRefresher is a backend that can ask one of its open sessions for
// the account's plan limits.
type planLimitsRefresher interface {
	// RefreshPlanLimits asks an open session and reports whether there was one.
	RefreshPlanLimits() bool
}

// StartPlanLimitRefresh re-reads the Codex plan limits every interval (zero
// turns the re-read off), but only on a Codex session that is open anyway:
// without one no process starts and the last values show with their age.
// Claude limits have no read; they arrive only from running Claude Code
// workers.
func (s *Service) StartPlanLimitRefresh(interval time.Duration) {
	s.planLimitsRefresh = interval
	if interval <= 0 {
		return
	}

	s.active.Add(1)
	go func() {
		defer s.active.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				s.refreshPlanLimits()
			case <-s.context.Done():
				return
			}
		}
	}()
}

func (s *Service) refreshPlanLimits() {
	backend, err := s.backends.Lookup(worker.Codex)
	if err != nil {
		return
	}
	if refresher, ok := backend.(planLimitsRefresher); ok {
		refresher.RefreshPlanLimits()
	}
}
