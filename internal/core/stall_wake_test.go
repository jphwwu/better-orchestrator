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
		// A new ack ID shows the return is the new episode, not the one
		// the ack confirmed.
		if got.err != nil || got.status.Stalled == nil || got.status.AckID == "" || got.status.AckID == first.AckID {
			t.Fatalf("second wait = %+v (%q), %v; want the new episode under a new ack ID", got.status.Stalled, got.status.AckID, got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the wait missed the new episode")
	}
	f.end()
}
