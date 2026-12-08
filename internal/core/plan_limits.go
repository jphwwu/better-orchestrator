package core

import (
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
)

type PlanLimits struct {
	codex.PlanLimits
	ReceivedAt time.Time `json:"received_at"`
}

func (s *Service) recordPlanLimits(incoming codex.PlanLimits, read bool) {
	hasWindows := incoming.HasWindows()
	if read && !hasWindows {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	limits := PlanLimits{PlanLimits: incoming, ReceivedAt: time.Now()}
	if previous := s.planLimits; hasWindows && previous != nil {
		fallback := previous.PlanLimits

		// A late initial read can fill missing metadata on the live snapshot.
		// Keep the live snapshot's window presence, percentages and timestamp.
		if read {
			if !previous.HasWindows() {
				return
			}

			limits = *previous
			fallback = incoming
		}

		if limits.PlanType == "" {
			limits.PlanType = fallback.PlanType
		}

		limits.Primary = fillRateLimitWindow(limits.Primary, fallback.Primary)
		limits.Secondary = fillRateLimitWindow(limits.Secondary, fallback.Secondary)
	}

	s.planLimits = &limits
}

func fillRateLimitWindow(window, fallback *codex.RateLimitWindow) *codex.RateLimitWindow {
	if window == nil || fallback == nil {
		return window
	}

	filled := *window
	if filled.DurationMins == 0 {
		filled.DurationMins = fallback.DurationMins
	}

	if filled.ResetsAt == 0 {
		filled.ResetsAt = fallback.ResetsAt
	}

	return &filled
}
