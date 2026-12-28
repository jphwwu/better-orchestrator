package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriterPromptReportsOnlyVerifiedCleanContent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
	}{
		{"unchanged", "(clean)"},
		{"mode", "differ from HEAD"},
		{"bytes", "differ from HEAD"},
		{"unknown", "uncommitted changes unavailable"},
		{"visible", "changes "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startWithCheckIn(t, t.TempDir(), cleanupRepository(t), nil, ReviewerOptions{}, nil)
			switch tc.name {
			case "mode":
				if err := os.Chmod(filepath.Join(f.checkout, "launch.sh"), 0755); err != nil {
					t.Fatal(err)
				}
			case "bytes":
				hideTaxEdit(t, f.checkout)
			case "unknown":
				gitFixture(t, f.checkout, "update-index", "--assume-unchanged", "tax.txt")
			case "visible":
				f.write("tax.txt", "secret-marker\n")
			}
			f.writer.reply <- "Done"
			f.wait(f.receipt.RequestID)
			input := SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Inspect the current checkout", SubmissionID: "follow-up"}
			next, err := f.Submit(input, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			// A second caller repeats a lost receipt while the adapter still
			// hasn't answered. Both must identify the same turn.
			again, err := f.Submit(input, Coordinator)
			if err != nil || again.RequestID != next.RequestID {
				t.Fatalf("replayed submit: %+v %v", again, err)
			}
			got := f.turn(f.writer)
			if got.RequestID != next.RequestID || !strings.Contains(got.Task, tc.want) || strings.Contains(got.Task, "(clean)") != (tc.name == "unchanged") ||
				strings.Contains(got.Task, "secret-marker") || strings.Contains(got.Task, f.checkout) {
				t.Errorf("unexpected prompt: %q", got.Task)
			}
			if tc.name == "bytes" {
				// The adapter never answers this turn. A canceled receiver
				// still cannot make the repeated submission start it again.
				if _, err := f.Cancel(next.WorkerID, CancelOptions{NoWIP: true}); err != nil {
					t.Fatal(err)
				}
				if got := f.wait(next.RequestID); got.Status != canceled {
					t.Fatalf("turn after cancel: %s", got.Status)
				}
				if replay, err := f.Submit(input, Coordinator); err != nil || replay.RequestID != next.RequestID || len(f.Snapshot().Requests) != 2 {
					t.Fatalf("replayed after cancel: %+v %v", replay, err)
				}
				return
			}
			f.writer.reply <- "Done"
			f.wait(next.RequestID)
			if tc.name == "mode" {
				f.stop()
				f.WaitForShutdown()
				restored := restartService(t, f.stateDir)
				repeated, err := restored.Submit(input, Coordinator)
				if err != nil || repeated.RequestID != next.RequestID || len(restored.Snapshot().Requests) != 2 {
					t.Fatalf("replayed after restart: %+v %v", repeated, err)
				}
			}
		})
	}
}

func TestEmptyReviewDoesNotCallHiddenChangesClean(t *testing.T) {
	t.Parallel()
	f := startWithCheckIn(t, t.TempDir(), cleanupRepository(t), []string{"make verify"}, reviewerWith(0), nil)
	hideTaxEdit(t, f.checkout)
	f.writer.reply <- "done"
	status := f.wait(f.receipt.RequestID)
	if status.Review == nil || status.Review.Status != reviewIncomplete || !strings.Contains(status.Review.CaptureError, "differ from HEAD") || status.Review.ReviewerRequestID != "" {
		t.Errorf("automatic empty review: %+v", status.Review)
	}
	_, err := f.StartIndependentReview(t.Context(), ReviewRequestInput{RequestID: f.receipt.RequestID, Reviewer: reviewerWith(0)})
	if err == nil || !strings.Contains(err.Error(), "differ from HEAD") {
		t.Errorf("manual empty review: %v", err)
	}
}

func TestVerifiedCleanOutcomeSurvivesRestartAndRunReplay(t *testing.T) {
	t.Parallel()
	f := startCheckFixture(t, t.TempDir(), StartInput{Repository: cleanupRepository(t), RunLabel: "example"}, nil)
	f.writer.reply <- "Done"
	result := f.wait(f.receipt.RequestID)
	assertWorktreeOutcome(t, result, "0", "false", "")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	input := RunWaitInput{RunLabel: "example", UntilQuiescent: true}
	bundle, err := f.WaitRun(ctx, "owner", false, input)
	if err != nil || bundle.BundleID == "" || len(bundle.Entries) != 1 {
		t.Fatalf("first run: %+v %v", bundle, err)
	}
	f.stop()
	f.WaitForShutdown()
	hideTaxEdit(t, f.checkout)
	restored := restartService(t, f.stateDir)
	status, err := restored.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	assertWorktreeOutcome(t, status.CoordinatorResult(false), "0", "false", "")
	replay, err := restored.WaitRun(ctx, "owner", false, input)
	if err != nil || !replay.Repeat || replay.BundleID != bundle.BundleID || len(replay.Entries) != 1 {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	assertWorktreeOutcome(t, replay.Entries[0], "0", "false", "")
}
