package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/claudecode"
	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestPlanLimitsHeaderKeepsSessionTabsAndFitsTheTerminal(t *testing.T) {
	now := time.Now()
	for _, width := range []int{120, 80, 50} {
		m := testModel(width, 24)
		m.data.PlanLimits = &core.PlanLimits{
			PlanLimits: codex.PlanLimits{PlanType: "plus", Primary: &codex.RateLimitWindow{UsedPercent: 5}},
			ReceivedAt: now.Add(-time.Minute),
		}
		m.sessions[1].planLimits = &core.PlanLimits{
			PlanLimits: codex.PlanLimits{
				PlanType:  "pro",
				Primary:   &codex.RateLimitWindow{UsedPercent: 31, DurationMins: 300, ResetsAt: now.Add(2 * time.Hour).Unix()},
				Secondary: &codex.RateLimitWindow{UsedPercent: 46, DurationMins: 10080, ResetsAt: now.Add(24 * time.Hour).Unix()},
			},
			ReceivedAt: now,
		}

		for _, expected := range []string{"Codex pro", "5h 31% used ↻", "7d 46% used ↻"} {
			find(t, m, expected)
		}
		if strings.Contains(m.View(), "Codex plus") {
			t.Fatalf("%d columns: header still shows the old plan", width)
		}
		for _, line := range screen(m) {
			if got := lipgloss.Width(line); got > width {
				t.Fatalf("%d columns: %q is %d cells wide", width, line, got)
			}
		}

		x, y := find(t, m, "website")
		m = click(m, x, y)
		if m.current != "b" {
			t.Fatalf("%d columns: plan limits displaced the session tab", width)
		}
		find(t, m, "Codex pro")
	}
}

func TestClaudePlanLimitsHeaderFitsWithCodexAndSessionTabs(t *testing.T) {
	now := time.Now()
	fiveHourUse, sevenDayUse := 0.30, 0.76
	for _, width := range []int{120, 80, 50} {
		m := testModel(width, 24)
		m.data.PlanLimits = &core.PlanLimits{
			PlanLimits: codex.PlanLimits{PlanType: "plus", Primary: &codex.RateLimitWindow{UsedPercent: 5}},
			ReceivedAt: now,
		}
		find(t, m, "Codex plus · 5% used")
		if strings.Contains(m.View(), "Claude ·") {
			t.Fatalf("%d columns: Claude header shown with no snapshot", width)
		}

		m.sessions[1].data.ClaudePlanLimits = &core.ClaudePlanLimits{
			ReceivedAt: now,
			Windows: map[claudecode.RateLimitType]core.ClaudePlanLimitWindow{
				claudecode.FiveHour: {
					RateLimitWindow: claudecode.RateLimitWindow{
						Status: claudecode.AllowedWarning, Utilization: &fiveHourUse, ResetsAt: now.Add(2 * time.Hour).Unix(),
					},
					ReceivedAt: now,
				},
				claudecode.SevenDay: {
					RateLimitWindow: claudecode.RateLimitWindow{
						Status: claudecode.Rejected, Utilization: &sevenDayUse, ResetsAt: now.Add(-time.Hour).Unix(),
					},
					ReceivedAt: now,
				},
			},
		}
		m.allTabs = m.sessions

		for _, expected := range []string{"Codex plus · 5% used", "Claude · 5h 30% used ↻2h warning", "7d 76% used ↻0m rejected (stale)"} {
			find(t, m, expected)
		}
		for _, line := range screen(m) {
			if got := lipgloss.Width(line); got > width {
				t.Fatalf("%d columns: %q is %d cells wide", width, line, got)
			}
		}

		x, y := find(t, m, "website")
		m = click(m, x, y)
		if m.current != "b" {
			t.Fatalf("%d columns: plan limits displaced the session tab", width)
		}
		find(t, m, "Claude · 5h 30%")

		m.applySnapshot(core.Snapshot{})
		if strings.Contains(m.View(), "Claude ·") {
			t.Fatalf("%d columns: Claude header survived an empty service snapshot", width)
		}
	}
}

func TestClaudePlanLimitsShowUnknownUtilizationWithoutAPercentage(t *testing.T) {
	now := time.Unix(1_796_659_200, 0)
	window := core.ClaudePlanLimitWindow{
		RateLimitWindow: claudecode.RateLimitWindow{Status: claudecode.Rejected, ResetsAt: now.Add(3 * time.Hour).Unix()},
		ReceivedAt:      now,
	}
	if got, want := claudePlanLimitWindow("7d", window, now), "7d ↻3h rejected"; got != want {
		t.Errorf("window = %q, want %q", got, want)
	}
}
