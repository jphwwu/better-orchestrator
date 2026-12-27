package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/claudecode"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func (m model) latestPlanLimits() *core.PlanLimits {
	latest := m.data.PlanLimits

	for _, tab := range m.sessions {
		candidate := tab.planLimits
		if candidate != nil && (latest == nil || candidate.ReceivedAt.After(latest.ReceivedAt)) {
			latest = candidate
		}
	}

	return latest
}

func (m model) planLimitLines() []string {
	if m.height < 6 {
		return nil
	}

	now := time.Now()
	lines := m.codexPlanLimitLines(now)
	lines = append(lines, m.claudePlanLimitLines(now)...)
	s := m.theme()
	for i, line := range lines {
		lines[i] = s.renderBar(nil, m.width, s.bar.Inherit(s.text).Render(" "+line))
	}

	return lines[:min(len(lines), m.height-5)]
}

func (m model) codexPlanLimitLines(now time.Time) []string {
	limits := m.latestPlanLimits()
	if limits == nil || !limits.HasWindows() {
		return nil
	}

	label := "Codex"
	if plan := clean(strings.ReplaceAll(limits.PlanType, "_", " ")); plan != "" {
		label += " " + plan
	}

	parts := []string{label}
	for _, window := range []*codex.RateLimitWindow{limits.Primary, limits.Secondary} {
		if window != nil {
			parts = append(parts, planLimitWindow(*window, now))
		}
	}

	text := ansi.Wrap(strings.Join(parts, " · "), max(1, m.width-2), "")
	return strings.Split(text, "\n")
}

func planLimitWindow(window codex.RateLimitWindow, now time.Time) string {
	label := strconv.Itoa(window.UsedPercent) + "% used"
	if window.DurationMins > 0 {
		label = minutesLabel(window.DurationMins) + " " + label
	}

	return label + resetCountdown(window.ResetsAt, now)
}

func (m model) claudePlanLimitLines(now time.Time) []string {
	limits := m.data.ClaudePlanLimits
	for _, tab := range m.allTabs {
		// The selected service is polled separately, including when it restarts.
		if tab.info.ID == m.current {
			continue
		}

		candidate := tab.data.ClaudePlanLimits
		if candidate != nil && (limits == nil || candidate.ReceivedAt.After(limits.ReceivedAt)) {
			limits = candidate
		}
	}

	if limits == nil || len(limits.Windows) == 0 {
		return nil
	}

	width := max(1, m.width-2)
	var lines []string
	line := "Claude"
	for _, key := range []struct {
		kind  claudecode.RateLimitType
		label string
	}{{claudecode.FiveHour, "5h"}, {claudecode.SevenDay, "7d"}} {
		window, ok := limits.Windows[key.kind]
		if !ok {
			continue
		}

		part := claudePlanLimitWindow(key.label, window, now)
		joined := line + " · " + part
		if line != "Claude" && ansi.StringWidth(joined) > width {
			lines = append(lines, line)
			line = part
		} else {
			line = joined
		}
	}

	lines = append(lines, line)
	return strings.Split(ansi.Wrap(strings.Join(lines, "\n"), width, ""), "\n")
}

func claudePlanLimitWindow(label string, window core.ClaudePlanLimitWindow, now time.Time) string {
	if window.Utilization != nil {
		label += fmt.Sprintf(" %.0f%% used", *window.Utilization*100)
	}

	label += resetCountdown(window.ResetsAt, now)
	switch window.Status {
	case claudecode.AllowedWarning:
		label += " warning"
	case claudecode.Rejected:
		label += " rejected"
	}

	if window.Stale(now) {
		label += " (stale)"
	}

	return label
}

func resetCountdown(resetsAt int64, now time.Time) string {
	if resetsAt <= 0 {
		return ""
	}

	minutes := max(0, (resetsAt-now.Unix()+59)/60)
	return " ↻" + minutesLabel(minutes)
}

func minutesLabel(minutes int64) string {
	if minutes >= 24*60 {
		// Long windows use days and hours at the header's scale.
		return strconv.FormatInt(minutes/(24*60), 10) + "d" + optionalUnit((minutes/60)%24, "h")
	}

	if minutes >= 60 {
		return strconv.FormatInt(minutes/60, 10) + "h" + optionalUnit(minutes%60, "m")
	}

	return strconv.FormatInt(minutes, 10) + "m"
}

func optionalUnit(value int64, unit string) string {
	if value == 0 {
		return ""
	}

	return strconv.FormatInt(value, 10) + unit
}
