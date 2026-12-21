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

func TestProcessEvidenceReleasesTheRecordOnlyAfterAConfirmedEnd(t *testing.T) {
	t.Parallel()
	var closedUnconfirmed ProcessEvidence
	released := 0
	closedUnconfirmed.ReleaseOnConfirmedEnd(func() error { released++; return nil })
	closedUnconfirmed.Close(func() {})
	if released != 0 {
		t.Fatalf("a session closed without a confirmed end released its record %d times", released)
	}

	var e ProcessEvidence
	e.ReleaseOnConfirmedEnd(func() error { released++; return nil })
	e.Ended(errors.New("a process still runs"))
	e.Close(func() {})
	e.Ended(errors.New("a process still runs"))
	if released != 0 {
		t.Fatalf("released %d times while the end is unconfirmed", released)
	}
	e.Ended(nil)
	e.Ended(nil)
	if released != 1 {
		t.Errorf("released %d times after the confirmation, want once", released)
	}
}

func TestProcessEvidenceRetriesAReleaseThatFailed(t *testing.T) {
	t.Parallel()
	var e ProcessEvidence
	attempts := 0
	e.ReleaseOnConfirmedEnd(func() error {
		attempts++
		if attempts == 1 {
			return errors.New("the record cannot be removed")
		}
		return nil
	})
	e.Ended(nil)
	e.Close(func() {})
	e.Ended(nil)
	e.Ended(nil)
	if attempts != 2 {
		t.Errorf("release ran %d times, want the failed one and one retry", attempts)
	}
}
