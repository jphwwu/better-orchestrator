package core

import (
	"context"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/claudecode"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestClaudePlanLimitsKeepIndependentWindowsAcrossPartialUpdates(t *testing.T) {
	t.Parallel()
	service := &Service{}
	if snapshot := service.Snapshot(); snapshot.ClaudePlanLimits != nil {
		t.Fatal("an unused service has Claude plan limits")
	}

	fiveHourUse, sevenDayUse := 0.30, 0.76
	now := time.Now()
	service.recordClaudePlanLimits(claudecode.PlanLimits{
		claudecode.FiveHour: {Status: claudecode.Allowed, Utilization: &fiveHourUse, ResetsAt: now.Add(time.Hour).Unix()},
		claudecode.SevenDay: {Status: claudecode.AllowedWarning, Utilization: &sevenDayUse, ResetsAt: now.Add(-time.Hour).Unix()},
	})
	first := service.Snapshot().ClaudePlanLimits
	newReset := now.Add(48 * time.Hour).Unix()
	service.recordClaudePlanLimits(claudecode.PlanLimits{
		claudecode.SevenDay: {Status: claudecode.Rejected, ResetsAt: newReset},
	})

	latest := service.Snapshot().ClaudePlanLimits
	if latest.Windows[claudecode.FiveHour] != first.Windows[claudecode.FiveHour] {
		t.Fatal("the five-hour window changed during a seven-day update")
	}

	previous := first.Windows[claudecode.SevenDay]
	window := latest.Windows[claudecode.SevenDay]
	if previous.Status != claudecode.AllowedWarning || previous.ResetsAt == newReset {
		t.Error("recording a new event mutated the prior snapshot")
	}
	if window.Status != claudecode.Rejected || window.ResetsAt != newReset || window.Utilization == nil || *window.Utilization != sevenDayUse {
		t.Fatalf("seven-day window = %+v after a partial update", window)
	}
	if !window.Stale(now) {
		t.Error("the usage reading from before the reset should still be marked stale")
	}
}

func TestClaudePlanLimitsStaleAtResetOrAfterThreeHours(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_796_659_200, 0)
	for _, test := range []struct {
		name       string
		receivedAt time.Time
		resetsAt   time.Time
		wantStale  bool
	}{
		{"fresh", now.Add(-time.Hour), now.Add(time.Hour), false},
		{"past reset", now.Add(-time.Hour), now.Add(-time.Minute), true},
		{"reset now", now.Add(-time.Hour), now, true},
		{"old snapshot", now.Add(-3 * time.Hour), now.Add(time.Hour), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			window := ClaudePlanLimitWindow{
				RateLimitWindow: claudecode.RateLimitWindow{ResetsAt: test.resetsAt.Unix()},
				ReceivedAt:      test.receivedAt,
			}
			if got := window.Stale(now); got != test.wantStale {
				t.Errorf("stale = %t, want %t", got, test.wantStale)
			}
		})
	}
}

func TestClaudePlanLimitsAreEmptyAfterServiceRestart(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	service, err := NewService(ctx, state, "", "")
	if err != nil {
		t.Fatal(err)
	}

	backend, err := service.backends.Lookup(worker.ClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	backend.(claudecode.Backend).ObservePlanLimits(claudecode.PlanLimits{claudecode.SevenDay: {Status: claudecode.Rejected}})
	if service.Snapshot().ClaudePlanLimits == nil {
		t.Fatal("the service did not record the backend's plan limits")
	}

	stop()
	service.WaitForShutdown()

	restarted, err := NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if restarted.Snapshot().ClaudePlanLimits != nil {
		t.Fatal("the restarted service retained Claude plan limits")
	}
}
