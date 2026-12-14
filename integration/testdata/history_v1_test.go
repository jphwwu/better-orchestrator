// Compiled only in the archived checkout. Exercise the old service with
// its own stored-session backend. Never construct or edit a record here.
package core

import (
	"os"
	"testing"
)

func TestHistoryFixture(t *testing.T) {
	dir := os.Getenv("HISTORY_FIXTURE")
	s := newStoredSessionService(t, dir, &storedSessionBackend{})
	if os.Getenv("READ_MIGRATED") != "" {
		if len(s.List().Workers) != 0 || len(s.HistoryProblems()) != 3 {
			t.Fatalf("older service unexpectedly restored migrated history: %+v", s.HistoryProblems())
		}
		// An accidental downgrade can admit a new worker in the old format.
		next, err := s.Start(StartInput{Repository: os.Getenv("FIXTURE_REPO"), Runtime: RuntimeOpenCode, Task: "after downgrade", Role: readOnly})
		if err != nil {
			t.Fatal(err)
		}
		if r, err := s.Wait(t.Context(), next.RequestID); err != nil || r.Status != completed {
			t.Fatalf("new worker = %+v, %v", r, err)
		}
		return
	}
	for _, role := range []string{writing, readOnly} {
		first, err := s.Start(StartInput{Repository: os.Getenv("FIXTURE_REPO"), Runtime: RuntimeOpenCode, Task: role, Role: role, WorkerOwner: WorkerOwner{OwnerID: "owner-" + role, OwnerLabel: "Fixture"}, SubmissionID: "start-" + role})
		if err != nil {
			t.Fatal(err)
		}
		if r, err := s.WaitForDelivery(t.Context(), first.RequestID); err != nil || r.Status != completed {
			t.Fatalf("first = %+v, %v", r, err)
		}
		if role == writing {
			second, err := s.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "undelivered", SubmissionID: "follow-up"}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			if r, err := s.Wait(t.Context(), second.RequestID); err != nil || r.Status != completed {
				t.Fatalf("follow-up = %+v, %v", r, err)
			}
		}
	}
	if _, err := s.WaitAnyBundle(t.Context(), "owner-writing", "", 0); err != nil {
		t.Fatal(err)
	}
}
