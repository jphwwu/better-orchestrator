package opencode

import (
	"context"
	"testing"
)

func TestFailedOpenKeepsTheSessionItOnlyResumed(t *testing.T) {
	recorded := false
	session := &Session{context: context.Background(), sessionID: "ses_owned", resumed: true}

	// A deletion would call session/delete on a Session without a process.
	session.deleteOwnSession(func(string) error {
		recorded = true
		return nil
	})

	if recorded {
		t.Fatal("a failed open reported a resumed session as removed")
	}
}

func TestWritingWorkerFallsBackWithTheSameNoteAsAReadOnlyWorker(t *testing.T) {
	session := &Session{canResume: true}

	_, resumed, err := session.resumeSession(context.Background(), WorkerPolicy{SourceCheckout: "/source"}, "ses_private")

	if resumed || err != nil || session.resumeNote != couldNotResumeNote || session.keptSessionID != "" {
		t.Fatalf("a private profile ends with its process, so the worker continues from excerpts with a note: "+
			"resumed=%v err=%v note=%q kept=%q", resumed, err, session.resumeNote, session.keptSessionID)
	}
}

func TestFreshSessionCarriesNoNoteWithoutAnOwnedSession(t *testing.T) {
	session := &Session{canResume: false}

	_, resumed, err := session.resumeSession(context.Background(), WorkerPolicy{Checkout: "/checkout"}, "")

	if resumed || err != nil || session.resumeNote != "" {
		t.Fatalf("a first session has nothing to resume: resumed=%v err=%v note=%q", resumed, err, session.resumeNote)
	}
}
