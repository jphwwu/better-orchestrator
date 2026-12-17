package providerquota

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"
)

// Meter is one limit of the OpenCode Go plan: the rolling five hours, the week
// or the month.
type Meter struct {
	// Name is 5h, weekly or monthly for the three documented meters, else
	// the name the answer gave.
	Name string
	// DurationMinutes is the length of a rolling window; zero for a month.
	DurationMinutes int64
	// UsedPercent and RemainingPercent are between 0 and 100; the answer
	// gives at least one of them.
	UsedPercent, RemainingPercent *float64
	// Status is the state the answer gives for the meter.
	Status   string
	ResetsAt time.Time
}

// OpenCodeGo reads the meters of the Go plan that key belongs to.
//
// The documentation names one meter per limit (rolling 5 hours, weekly,
// monthly) with a status, a percentage and resetsAt, but not every field
// name, so the reader accepts the usual spellings: a list under meters,
// limits, usage or data, or an object keyed by the meter's name.
func (c Client) OpenCodeGo(ctx context.Context, key string) ([]Meter, error) {
	var answer any
	if err := c.get(ctx, orDefault(c.OpenCodeGoUsage, OpenCodeGoUsageURL), key, &answer); err != nil {
		return nil, err
	}

	meters := parseMeters(answer)
	if len(meters) == 0 {
		return nil, ErrShape
	}

	return meters, nil
}

func parseMeters(answer any) []Meter {
	var meters []Meter
	add := func(name string, value any) {
		fields, ok := value.(map[string]any)
		if !ok {
			return
		}
		if meter, ok := parseMeter(name, fields); ok {
			meters = append(meters, meter)
		}
	}
	walk := func(value any) bool {
		switch typed := value.(type) {
		case []any:
			for _, entry := range typed {
				add("", entry)
			}
			return len(meters) > 0
		case map[string]any:
			for name, entry := range typed {
				add(name, entry)
			}
			return len(meters) > 0
		}
		return false
	}

	if object, ok := answer.(map[string]any); ok {
		for _, key := range []string{"meters", "limits", "usage", "data"} {
			if inner, found := object[key]; found {
				if nested, ok := inner.(map[string]any); ok {
					for _, deeper := range []string{"meters", "limits"} {
						if value, found := nested[deeper]; found && walk(value) {
							return sortMeters(meters)
						}
					}
				}
				if walk(inner) {
					return sortMeters(meters)
				}
			}
		}
	}
	walk(answer)

	return sortMeters(meters)
}

var meterOrder = map[string]int{"5h": 0, "weekly": 1, "monthly": 2}

func sortMeters(meters []Meter) []Meter {
	sort.SliceStable(meters, func(i, j int) bool {
		a, foundA := meterOrder[meters[i].Name]
		b, foundB := meterOrder[meters[j].Name]
		switch {
		case foundA && foundB:
			return a < b
		case foundA != foundB:
			return foundA
		default:
			return meters[i].Name < meters[j].Name
		}
	})
	return meters
}

func parseMeter(name string, fields map[string]any) (Meter, bool) {
	for _, key := range []string{"name", "id", "window", "period", "type", "limit", "key", "interval"} {
		if value, ok := fields[key].(string); ok && value != "" {
			name = value
			break
		}
	}

	meter := Meter{Name: name}
	meter.Name, meter.DurationMinutes = normalizeMeterName(name)
	if value, ok := percent(fields, "usedPercent", "used_percent", "percentUsed", "percent_used", "usagePercent", "usage_percent",
		"usedPercentage", "used_percentage", "percent", "percentage"); ok {
		meter.UsedPercent = &value
	}
	if value, ok := number(fields, "utilization"); ok && meter.UsedPercent == nil {
		if value <= 1 {
			value *= 100
		}
		value = clampPercent(value)
		meter.UsedPercent = &value
	}
	if value, ok := percent(fields, "remainingPercent", "remaining_percent", "percentRemaining", "percent_remaining",
		"remainingPercentage", "remaining_percentage"); ok {
		meter.RemainingPercent = &value
	}
	if meter.UsedPercent == nil && meter.RemainingPercent == nil {
		return Meter{}, false
	}
	if status, ok := fields["status"].(string); ok {
		meter.Status = status
	}
	for _, key := range []string{"resetsAt", "resets_at", "resetAt", "reset_at", "resetTime", "reset_time"} {
		if at, ok := timeValue(fields[key]); ok {
			meter.ResetsAt = at
			break
		}
	}

	return meter, meter.Name != ""
}

// normalizeMeterName maps the names of the documented meters to 5h, weekly
// and monthly with their length; another name stays as it is.
func normalizeMeterName(name string) (string, int64) {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "5h") || strings.Contains(lower, "five") || strings.Contains(lower, "rolling") || strings.Contains(lower, "hour"):
		return "5h", 300
	case strings.Contains(lower, "week"):
		return "weekly", 7 * 24 * 60
	case strings.Contains(lower, "month"):
		return "monthly", 0
	}
	return name, 0
}

func percent(fields map[string]any, keys ...string) (float64, bool) {
	value, ok := number(fields, keys...)
	return clampPercent(value), ok
}

func clampPercent(value float64) float64 { return math.Min(math.Max(value, 0), 100) }

func number(fields map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		if value, ok := fields[key].(float64); ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
			return value, true
		}
	}
	return 0, false
}

// timeValue reads an RFC 3339 time or a Unix time in seconds or milliseconds.
func timeValue(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case string:
		at, err := time.Parse(time.RFC3339, typed)
		return at.UTC(), err == nil
	case float64:
		if typed <= 0 {
			return time.Time{}, false
		}
		if typed > 1e12 {
			return time.UnixMilli(int64(typed)).UTC(), true
		}
		return time.Unix(int64(typed), 0).UTC(), true
	}
	return time.Time{}, false
}
