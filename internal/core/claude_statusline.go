package core

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"time"
)

// ClaudeStatuslineInterval is the least time between two writes of the
// statusline reporter: Claude Code runs a statusline command often.
const ClaudeStatuslineInterval = 60 * time.Second

// claudeStatuslineWindows are the windows of rate_limits in the JSON Claude
// Code passes to a statusline command, each optional.
var claudeStatuslineWindows = []string{"five_hour", "seven_day", "spend_limit"}

// ErrNoRateLimits says the statusline JSON held no usable rate_limits.
var ErrNoRateLimits = errors.New("the statusline JSON holds no usable rate_limits")

// ReportClaudeStatusline writes the rate_limits of the JSON Claude Code passes
// to a statusline command into plan-limits.json in root, with now as their
// read time, so account_quotas shows the Claude limits without a running
// Claude Code worker. Nothing else of the JSON is kept: it names the session,
// the model and the directory. It writes at most once in
// ClaudeStatuslineInterval and reports whether it wrote. Per window the
// newest value wins, also against the values of Claude Code workers.
func ReportClaudeStatusline(root string, statusline []byte, now time.Time) (bool, error) {
	windows, err := parseClaudeStatusline(statusline, now)
	if err != nil {
		return false, err
	}

	file := &planLimitsFile{path: filepath.Join(root, PlanLimitsFileName)}
	if recentStatuslineWrite(file.read(), now) {
		return false, nil
	}

	written := false
	err = file.updateIf(func(doc *planLimitsDocument) bool {
		if recentStatuslineWrite(*doc, now) {
			return false
		}
		doc.mergeClaude(windows)
		doc.ClaudeStatuslineAt = now.UTC()
		written = true
		return true
	})

	return written && err == nil, err
}

// recentStatuslineWrite reports a write of the reporter within the interval.
// A write time ahead of now, from a clock that was set back, does not count.
func recentStatuslineWrite(doc planLimitsDocument, now time.Time) bool {
	at := doc.ClaudeStatuslineAt
	return !at.IsZero() && !at.After(now) && now.Sub(at) < ClaudeStatuslineInterval
}

// parseClaudeStatusline reads rate_limits: per window used_percentage (0 to
// 100) and resets_at (Unix seconds, or an RFC 3339 time). A window whose reset
// time has passed is left out: its share belongs to a window that is over.
func parseClaudeStatusline(statusline []byte, now time.Time) (map[string]storedWindow, error) {
	var input struct {
		RateLimits map[string]json.RawMessage `json:"rate_limits"`
	}
	if err := json.Unmarshal(statusline, &input); err != nil {
		return nil, errors.New("the statusline input is not JSON")
	}

	windows := map[string]storedWindow{}
	for _, name := range claudeStatuslineWindows {
		var window struct {
			UsedPercentage *float64        `json:"used_percentage"`
			ResetsAt       json.RawMessage `json:"resets_at"`
		}
		raw, found := input.RateLimits[name]
		if !found || json.Unmarshal(raw, &window) != nil || window.UsedPercentage == nil {
			continue
		}
		used := *window.UsedPercentage
		if math.IsNaN(used) || used < 0 || used > 100 {
			continue
		}

		stored := storedWindow{UsedPercent: ptr(used), ReadAt: now.UTC(), UtilizationExpiresAt: now.Add(claudePlanLimitsMaxAge).UTC()}
		if resetsAt, ok := statuslineTime(window.ResetsAt); ok {
			if !resetsAt.After(now) {
				continue
			}
			stored.ResetsAt = resetsAt
			if resetsAt.Before(stored.UtilizationExpiresAt) {
				stored.UtilizationExpiresAt = resetsAt
			}
		}
		windows[name] = stored
	}
	if len(windows) == 0 {
		return nil, ErrNoRateLimits
	}

	return windows, nil
}

func statuslineTime(raw json.RawMessage) (time.Time, bool) {
	var seconds float64
	if json.Unmarshal(raw, &seconds) == nil && seconds > 0 {
		if seconds > 1e12 {
			return time.UnixMilli(int64(seconds)).UTC(), true
		}
		return time.Unix(int64(seconds), 0).UTC(), true
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if at, err := time.Parse(time.RFC3339, text); err == nil {
			return at.UTC(), true
		}
	}
	return time.Time{}, false
}
