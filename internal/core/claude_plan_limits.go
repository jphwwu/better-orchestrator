package core

import (
	"maps"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/claudecode"
)

const claudePlanLimitsMaxAge = 3 * time.Hour

type ClaudePlanLimits struct {
	Windows    map[claudecode.RateLimitType]ClaudePlanLimitWindow `json:"windows"`
	ReceivedAt time.Time                                          `json:"received_at"`
}

type ClaudePlanLimitWindow struct {
	claudecode.RateLimitWindow
	ReceivedAt time.Time `json:"received_at"`
	// A status-only update can refresh the window but cannot refresh its last usage reading.
	UtilizationExpiresAt time.Time `json:"utilization_expires_at,omitzero"`
}

func (w ClaudePlanLimitWindow) Stale(now time.Time) bool {
	return !now.Before(w.ReceivedAt.Add(claudePlanLimitsMaxAge)) ||
		(w.ResetsAt > 0 && now.Unix() >= w.ResetsAt) ||
		(!w.UtilizationExpiresAt.IsZero() && !now.Before(w.UtilizationExpiresAt))
}

func (s *Service) recordClaudePlanLimits(incoming claudecode.PlanLimits) {
	if len(incoming) == 0 {
		return
	}

	stored := s.updateClaudePlanLimits(incoming)
	s.persistPlanLimits(func(doc *planLimitsDocument) { doc.mergeClaude(stored) })
}

// updateClaudePlanLimits records the windows a worker reported and returns
// them to share with the other services.
func (s *Service) updateClaudePlanLimits(incoming claudecode.PlanLimits) map[string]storedWindow {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.currentTime()
	windows := make(map[claudecode.RateLimitType]ClaudePlanLimitWindow)
	if previous := s.claudePlanLimits; previous != nil {
		maps.Copy(windows, previous.Windows)
	}

	for kind, update := range incoming {
		previous := windows[kind]
		window := update.WithFallback(previous.RateLimitWindow)
		expiresAt := previous.UtilizationExpiresAt
		if update.Utilization != nil {
			expiresAt = now.Add(claudePlanLimitsMaxAge)
			if reset := time.Unix(window.ResetsAt, 0); window.ResetsAt > 0 && reset.Before(expiresAt) {
				expiresAt = reset
			}
		}

		windows[kind] = ClaudePlanLimitWindow{RateLimitWindow: window, ReceivedAt: now, UtilizationExpiresAt: expiresAt}
	}

	s.claudePlanLimits = &ClaudePlanLimits{Windows: windows, ReceivedAt: now}

	stored := make(map[string]storedWindow, len(incoming))
	for kind := range incoming {
		stored[string(kind)] = storedClaudeWindow(windows[kind])
	}

	return stored
}

func storedClaudeWindow(w ClaudePlanLimitWindow) storedWindow {
	stored := storedWindow{Status: string(w.Status), ReadAt: w.ReceivedAt.UTC()}
	if !w.UtilizationExpiresAt.IsZero() {
		stored.UtilizationExpiresAt = w.UtilizationExpiresAt.UTC()
	}
	if w.Utilization != nil {
		stored.UsedPercent = ptr(*w.Utilization * 100)
	}
	if w.ResetsAt > 0 {
		stored.ResetsAt = time.Unix(w.ResetsAt, 0).UTC()
	}

	return stored
}
