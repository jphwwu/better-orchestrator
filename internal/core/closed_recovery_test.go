package core

import (
	"testing"
	"time"
)

func TestRecoveryStampsOnlyTheClosuresItMakes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	service := &Service{now: func() time.Time { return now }}

	interrupted := Worker{}
	if !service.closeRecoveredWorker(&interrupted) || !interrupted.Closed || !interrupted.ClosedAt.Equal(now) {
		t.Errorf("interrupted worker = closed %v at %v, want closed now", interrupted.Closed, interrupted.ClosedAt)
	}

	earlier := now.Add(-time.Hour)
	for _, closedAt := range []time.Time{{}, earlier} {
		before := Worker{Closed: true, ClosedAt: closedAt}
		if service.closeRecoveredWorker(&before) || !before.ClosedAt.Equal(closedAt) {
			t.Errorf("worker closed earlier at %v got close time %v", closedAt, before.ClosedAt)
		}
	}
}
