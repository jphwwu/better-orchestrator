package codex

import "encoding/json"

const (
	planLimitsReadID = "-1"
	// planLimitsRefreshID marks a later re-read of an open session: its answer
	// is a fresh snapshot, where the answer to the first read only fills in
	// what the live updates lack.
	planLimitsRefreshID = "-2"
)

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

// RefreshPlanLimits asks the open App Server for the account's limits again.
// Like the first read it is answered on the reader, off the worker's path.
func (s *Session) RefreshPlanLimits() error {
	return s.send(message{ID: json.RawMessage(planLimitsRefreshID), Method: "account/rateLimits/read"})
}

func (s *Session) handlePlanLimits(event message) bool {
	answer := event.Method == "" && (string(event.ID) == planLimitsReadID || string(event.ID) == planLimitsRefreshID)
	refresh := answer && string(event.ID) == planLimitsRefreshID
	read := answer && !refresh
	update := event.Method == "account/rateLimits/updated" && event.ID == nil
	if !answer && !update {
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
	if answer {
		body = event.Result
	}

	if err := json.Unmarshal(body, &payload); err == nil && payload.Limits != nil &&
		(answer || payload.Limits.LimitID == "" || payload.Limits.LimitID == "codex") {
		// A re-read without windows says nothing: it clears no limits.
		if refresh && !payload.Limits.PlanLimits.HasWindows() {
			return true
		}

		s.observePlanLimits(payload.Limits.PlanLimits, read)
	}

	return true
}
