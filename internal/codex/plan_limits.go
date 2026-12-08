package codex

import "encoding/json"

const planLimitsReadID = "-1"

type RateLimitWindow struct {
	UsedPercent  int   `json:"usedPercent"`
	DurationMins int64 `json:"windowDurationMins"`
	ResetsAt     int64 `json:"resetsAt"`
}

type PlanLimits struct {
	PlanType  string           `json:"planType,omitempty"`
	Primary   *RateLimitWindow `json:"primary,omitempty"`
	Secondary *RateLimitWindow `json:"secondary,omitempty"`
}

func (limits PlanLimits) HasWindows() bool {
	return limits.Primary != nil || limits.Secondary != nil
}

func (s *Session) RequestPlanLimits() {
	// The reader handles this response separately, so a slow or unsupported
	// account method cannot delay the worker's next RPC.
	_ = s.send(message{ID: json.RawMessage(planLimitsReadID), Method: "account/rateLimits/read"})
}

func (s *Session) handlePlanLimits(event message) bool {
	read := event.Method == "" && string(event.ID) == planLimitsReadID
	update := event.Method == "account/rateLimits/updated" && event.ID == nil
	if !read && !update {
		return false
	}

	if s.observePlanLimits == nil || event.Error != nil {
		return true
	}

	var payload struct {
		Limits *struct {
			PlanLimits
			LimitID string `json:"limitId"`
		} `json:"rateLimits"`
	}
	body := event.Params
	if read {
		body = event.Result
	}

	if err := json.Unmarshal(body, &payload); err == nil && payload.Limits != nil &&
		(read || payload.Limits.LimitID == "" || payload.Limits.LimitID == "codex") {
		s.observePlanLimits(payload.Limits.PlanLimits, read)
	}

	return true
}
