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
	if stored := s.updatePlanLimits(incoming, read); stored != nil {
		s.persistPlanLimits(func(doc *planLimitsDocument) { doc.mergeCodex(stored) })
	}
}

// updatePlanLimits records what Codex reported and returns the snapshot to
// share with the other services, or nil when nothing changed.
func (s *Service) updatePlanLimits(incoming codex.PlanLimits, read bool) *storedCodex {
	hasWindows := incoming.HasWindows()
	if read && !hasWindows {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	limits := PlanLimits{PlanLimits: incoming, ReceivedAt: s.currentTime()}
	if previous := s.planLimits; hasWindows && previous != nil {
		fallback := previous.PlanLimits

		// A late initial read can fill missing metadata on the live snapshot.
		// Keep the live snapshot's window presence, percentages and timestamp.
		if read {
			if !previous.HasWindows() {
				return nil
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

	return storedCodexSnapshot(limits)
}

func storedCodexSnapshot(limits PlanLimits) *storedCodex {
	window := func(w *codex.RateLimitWindow) *storedWindow {
		if w == nil {
			return nil
		}

		stored := &storedWindow{UsedPercent: ptr(float64(w.UsedPercent)), DurationMinutes: w.DurationMins}
		if w.ResetsAt > 0 {
			stored.ResetsAt = time.Unix(w.ResetsAt, 0).UTC()
		}

		return stored
	}

	return &storedCodex{ReadAt: limits.ReceivedAt.UTC(), PlanType: limits.PlanType, Primary: window(limits.Primary), Secondary: window(limits.Secondary)}
}

// ptr returns a pointer to a copy of value.
func ptr[T any](value T) *T { return &value }

// clonePtr returns a pointer to a copy of what value points to, or nil.
func clonePtr[T any](value *T) *T {
	if value == nil {
		return nil
	}
	return ptr(*value)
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
