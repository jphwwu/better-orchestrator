package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestStalledWorkerShowsTheStallBeforeItsActivity(t *testing.T) {
	worker := core.Worker{Status: "working", LatestActivity: "No answer from the model provider for 12 min",
		Stalled: &core.Stall{Since: time.Now(), Seconds: 720, LimitSeconds: 600}}

	if activity := workerActivity(worker); !strings.HasPrefix(activity, "Stalled for 12 min · ") {
		t.Fatalf("activity = %q", activity)
	}

	worker.Stalled = nil
	if activity := workerActivity(worker); strings.Contains(activity, "Stalled") {
		t.Fatalf("recovered worker still shows a stall: %q", activity)
	}
}
