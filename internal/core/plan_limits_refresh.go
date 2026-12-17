package core

import (
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// DefaultPlanLimitsRefresh is how often a service asks an open Codex session
// for the account's plan limits again.
const DefaultPlanLimitsRefresh = 5 * time.Minute

// StartPlanLimitRefresh re-reads the Codex plan limits every interval (zero
// turns the re-read off), but only on a Codex session that is open anyway:
// without one account_quotas reads them with a short App Server at most every
// five minutes (account_quotas_reads.go). Claude limits have no read; they
// arrive from running Claude Code workers and the statusline reporter.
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
	for _, runtime := range s.backends.Runtimes() {
		backend, _ := s.backends.Lookup(runtime)
		if refresher, ok := backend.(worker.PlanLimitsRefresher); ok {
			refresher.RefreshPlanLimits()
		}
	}
}
