package core

import (
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWaitWithItsOwnStallLimitReturnsTheNextEpisodeAfterAnEvent(t *testing.T) {
	f := startStallFixture(t, time.Hour, 0)
	f.do(func(req worker.Request) { req.PromptSent() })
	stall := stallLimit
	first, err := f.waitWithStalls(t.Context(), &stall, "")
	if err != nil || first.Stalled == nil {
		t.Fatalf("first wait = %+v, %v", first.Stalled, err)
	}

	// The next wait confirms the returned episode and starts during it. One
	// event starts a new one, which nothing announces, since the worker's
	// limit is an hour.
	type outcome struct {
		status RequestStatus
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		status, err := f.waitWithStalls(t.Context(), &stall, first.AckID)
		done <- outcome{status, err}
	}()
	time.Sleep(stallLimit / 2)
	f.do(func(req worker.Request) { req.ObserveEvent() })

	select {
	case got := <-done:
		if got.err != nil || got.status.Stalled == nil {
			t.Fatalf("second wait = %+v, %v", got.status.Stalled, got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the wait missed the new episode")
	}
	f.end()
}
