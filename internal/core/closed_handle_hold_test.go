package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// closedEnder is a session without HoldsWorktree whose handle is closed. Its
// end is confirmed once ended is set.
type closedEnder struct {
	shutdownSession
	mu     sync.Mutex
	ended  bool
	closes int
	asks   int
}

func (s *closedEnder) Close() { s.mu.Lock(); s.closes++; s.mu.Unlock() }

func (s *closedEnder) EndWorkerProcesses() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asks++
	if s.ended {
		return nil
	}
	return errors.New("a command still writes")
}

func (s *closedEnder) confirm() { s.mu.Lock(); s.ended = true; s.mu.Unlock() }

// A closed handle keeps the hold, a session that replaces it does not clear it,
// and a late confirmation releases the worktree once.
func TestClosedHandleKeepsTheHoldUntilALateConfirmation(t *testing.T) {
	t.Parallel()
	s := &Service{}
	run := &workerRun{}
	old := &closedEnder{}

	s.holdWorktree(run, old, false)
	s.holdWorktree(run, old, true)
	// The worker's later session ended cleanly; it must not clear the old hold.
	later := &closedEnder{shutdownSession: shutdownSession{reusable: true}, ended: true}
	s.holdWorktree(run, later, false)

	for range 2 {
		err := s.endForHandover(run)
		if err == nil || !strings.Contains(err.Error(), "a command still writes") {
			t.Fatalf("handover = %v, want the reason", err)
		}
	}
	if later.asks != 0 {
		t.Error("the later session was asked about the old one's processes")
	}
	if err := s.settleWorktree(context.Background(), run, nil); err == nil {
		t.Fatal("the worktree was released without a confirmation")
	}

	old.confirm()
	if err := s.settleWorktree(context.Background(), run, nil); err != nil {
		t.Fatalf("settle after the confirmation = %v", err)
	}
	asks := old.asks
	if err := s.settleWorktree(context.Background(), run, nil); err != nil || old.asks != asks {
		t.Errorf("settle again = %v, asked %d times more", err, old.asks-asks)
	}
}

// A session that ended cleanly holds nothing for the next request.
func TestConfirmedEnderOnlySessionDoesNotHold(t *testing.T) {
	t.Parallel()
	s := &Service{}
	run := &workerRun{}
	session := &closedEnder{ended: true}
	s.holdWorktree(run, session, false)
	if err := s.settleWorktree(context.Background(), run, nil); err != nil || session.asks != 0 {
		t.Errorf("settle = %v, asked %d times; want a free worktree", err, session.asks)
	}
}

func TestReusableEnderOnlySessionKeepsAndReleasesUnconfirmedHold(t *testing.T) {
	t.Parallel()
	service := &Service{}
	run := &workerRun{}
	session := &closedEnder{shutdownSession: shutdownSession{reusable: true}}
	service.holdWorktree(run, session, true)
	service.holdWorktree(run, session, false)
	if err := service.settleWorktree(t.Context(), run, nil); err == nil {
		t.Fatal("an observation before another sweep released the unconfirmed hold")
	}
	session.confirm()
	if err := service.settleWorktree(t.Context(), run, nil); err != nil {
		t.Fatal(err)
	}
	if run.holder != nil || run.unconfirmed {
		t.Fatal("a confirmed ender-only session still holds the worktree")
	}
}
