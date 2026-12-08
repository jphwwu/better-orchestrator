package claudecode

import (
	"encoding/json"
	"time"
)

type RateLimitType string

const (
	FiveHour RateLimitType = "five_hour"
	SevenDay RateLimitType = "seven_day"
)

type RateLimitStatus string

const (
	Allowed        RateLimitStatus = "allowed"
	AllowedWarning RateLimitStatus = "allowed_warning"
	Rejected       RateLimitStatus = "rejected"
)

type RateLimitWindow struct {
	Status      RateLimitStatus `json:"status,omitempty"`
	ResetsAt    int64           `json:"resetsAt,omitempty"`
	Utilization *float64        `json:"utilization,omitempty"`
}

type PlanLimits map[RateLimitType]RateLimitWindow

func readPlanLimits(raw json.RawMessage) PlanLimits {
	var event struct {
		RateLimitWindow
		Type    RateLimitType                     `json:"rateLimitType"`
		Windows map[RateLimitType]RateLimitWindow `json:"unifiedWindows"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return nil
	}

	limits := make(PlanLimits)
	for _, kind := range []RateLimitType{FiveHour, SevenDay} {
		window := event.Windows[kind].validated()
		if kind == event.Type {
			window = event.RateLimitWindow.validated().WithFallback(window)
		}

		if window != (RateLimitWindow{}) {
			limits[kind] = window
		}
	}

	return limits
}

func (w RateLimitWindow) validated() RateLimitWindow {
	switch w.Status {
	case Allowed, AllowedWarning, Rejected:
	default:
		w.Status = ""
	}

	if w.ResetsAt < 0 {
		w.ResetsAt = 0
	}

	if w.Utilization != nil && (*w.Utilization < 0 || *w.Utilization > 1) {
		w.Utilization = nil
	}

	return w
}

// WithFallback fills the fields w lacks from previous. A reset time that has
// passed is not inherited: the window has rolled over and the update says
// nothing about the next one.
func (w RateLimitWindow) WithFallback(previous RateLimitWindow) RateLimitWindow {
	if w.Status == "" {
		w.Status = previous.Status
	}

	if w.ResetsAt == 0 && previous.ResetsAt > time.Now().Unix() {
		w.ResetsAt = previous.ResetsAt
	}

	if w.Utilization == nil {
		w.Utilization = previous.Utilization
	}

	return w
}
