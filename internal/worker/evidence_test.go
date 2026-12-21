package worker

import (
	"errors"
	"testing"
)

func TestProcessEvidenceIsRemovedAtCloseWhenTheEndWasConfirmed(t *testing.T) {
	t.Parallel()
	var e ProcessEvidence
	removed := 0
	e.Ended(nil)
	e.Close(func() { removed++ })
	e.Close(func() { removed++ })
	e.Ended(nil)
	if removed != 1 || !e.Closed() {
		t.Errorf("removed %d times, closed %v; want once", removed, e.Closed())
	}
}

func TestProcessEvidenceStaysUntilALateConfirmation(t *testing.T) {
	t.Parallel()
	var e ProcessEvidence
	removed := 0
	e.Ended(errors.New("a process still runs"))
	e.Close(func() { removed++ })
	e.Ended(errors.New("a process still runs"))
	if removed != 0 {
		t.Fatalf("evidence removed %d times while the end is unconfirmed", removed)
	}
	e.Ended(nil)
	e.Ended(nil)
	if removed != 1 {
		t.Errorf("removed %d times after the confirmation, want once", removed)
	}
}

func TestProcessEvidenceOfAnOpenSessionIsKept(t *testing.T) {
	t.Parallel()
	var e ProcessEvidence
	e.Ended(nil)
	e.Ended(errors.New("a process still runs"))
	if e.Closed() {
		t.Error("an open session reports closed")
	}
}
