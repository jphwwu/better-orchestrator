package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func (f *checkFixture) write(path, content string) {
	f.Helper()
	full := filepath.Join(f.checkout, path)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0600); err != nil {
		f.Fatal(err)
	}
}

// A service stop during the check must not finish the request: it stays
// working with the check running, and recovery marks both interrupted. It is
// not completed, not reviewed, and a correction loop does not stop as
// "unchanged code".
func TestServiceStopDuringTheCheckLeavesTheRequestForRecovery(t *testing.T) {
	t.Parallel()
	script := &checkScript{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	f := startWithCheck(t, []string{"sleep 600"}, reviewerWith(1), script)
	f.edit("41")
	f.writer.reply <- "Implemented."
	<-script.entered
	f.stop()
	f.WaitForShutdown()

	ctx, stop := context.WithCancel(t.Context())
	restarted, err := NewService(ctx, f.stateDir, "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); restarted.WaitForShutdown() })

	status, err := restarted.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != interrupted || status.Check == nil || status.Check.Status != interrupted {
		t.Fatalf("after the restart: status %q, check %+v", status.Status, status.Check)
	}
	if status.Review != nil || (status.Correction != nil && status.Correction.StopReason == "unchanged code") {
		t.Fatalf("the request was finished as if the check had ended: review %+v, correction %+v", status.Review, status.Correction)
	}
	f.noTurn(f.reviewer)
}

// A check that rewrites a file or leaves new files Git does not ignore
// fails, names the paths, and goes back to the writer like any failed check.
func TestCheckThatChangesTheWorktreeFailsAndNamesThePaths(t *testing.T) {
	t.Parallel()
	script := &checkScript{}
	f := startWithCheck(t, []string{"make build"}, reviewerWith(1), script)
	script.effect = func(call int, _ sandbox.HostCommand) {
		if call == 0 {
			f.write("target/classes/A.class", "bytes")
			f.write("target/classes/B.class", "bytes")
			f.write("build/out.txt", "output")
			f.write("answer", "rewritten by the check")
		}
	}
	f.edit("41")
	f.writer.reply <- "Implemented."

	original := f.wait(f.receipt.RequestID)
	if original.Check == nil || original.Check.Status != checkFailed || original.Check.Commands[0].ExitCode != 0 {
		t.Fatalf("check = %+v", original.Check)
	}
	if want := []string{"answer", "build/", "target/"}; !slices.Equal(original.Check.ChangedPaths, want) {
		t.Fatalf("changed paths = %v, want %v", original.Check.ChangedPaths, want)
	}
	if original.Review != nil {
		t.Fatalf("the review started after the check changed the worktree: %+v", original.Review)
	}
	f.noTurn(f.reviewer)

	fix := f.turn(f.writer)
	if want := "the check changed the worktree: answer, build/, target/; build output must be ignored by Git, and a check must not rewrite files"; !strings.Contains(fix.Task, want) {
		t.Fatalf("correction task lacks %q:\n%s", want, fix.Task)
	}
	if err := os.RemoveAll(filepath.Join(f.checkout, "target")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.checkout, "build")); err != nil {
		t.Fatal(err)
	}
	f.edit("42")
	f.writer.reply <- "Cleaned up."

	second := f.wait(original.Correction.Rounds[1].WriterRequestID)
	if second.Check == nil || second.Check.Status != checkPassed || second.Review == nil {
		t.Fatalf("after the fix: check %+v, review %+v", second.Check, second.Review)
	}
	f.turn(f.reviewer)
}

// Build output that Git ignores is not a change.
func TestCheckWithIgnoredBuildOutputPasses(t *testing.T) {
	t.Parallel()
	script := &checkScript{}
	f := startWithCheck(t, []string{"make build"}, reviewerWith(0), script)
	script.effect = func(call int, _ sandbox.HostCommand) { f.write("target/classes/A.class", "bytes") }
	f.edit("41")
	f.write(".gitignore", "target/\n")
	f.writer.reply <- "Implemented."

	status := f.wait(f.receipt.RequestID)
	if status.Check == nil || status.Check.Status != checkPassed || len(status.Check.ChangedPaths) != 0 {
		t.Fatalf("check = %+v", status.Check)
	}
	f.turn(f.reviewer)
}

// An edit by someone else while a long check runs is detected too, and the
// writer is told which paths changed.
func TestEditDuringTheCheckIsReportedAsAChangedWorktree(t *testing.T) {
	t.Parallel()
	script := &checkScript{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	f := startWithCheck(t, []string{"make test"}, reviewerWith(1), script)
	f.edit("41")
	f.writer.reply <- "Implemented."
	<-script.entered
	f.write("notes.txt", "written by someone else")
	close(script.block)

	status := f.wait(f.receipt.RequestID)
	if status.Check == nil || status.Check.Status != checkFailed || !slices.Equal(status.Check.ChangedPaths, []string{"notes.txt"}) {
		t.Fatalf("check = %+v", status.Check)
	}
	if fix := f.turn(f.writer); !strings.Contains(fix.Task, "notes.txt") || !strings.Contains(fix.Task, "edited the worktree while the check ran") {
		t.Fatalf("correction task:\n%s", fix.Task)
	}
}

// The base may fail the check already: a writer that changed nothing on its
// first request still gets the failure as a correction.
func TestFailedCheckOfAFirstRequestThatChangedNothingStillGoesBackToTheWriter(t *testing.T) {
	t.Parallel()
	script := &checkScript{answers: []sandbox.CommandRun{failedRun(1, "boom")}}
	f := startWithCheck(t, []string{"make build"}, reviewerWith(2), script)
	f.writer.reply <- "Nothing to change."

	status := f.wait(f.receipt.RequestID)
	if status.Check == nil || status.Check.Status != checkFailed {
		t.Fatalf("check = %+v", status.Check)
	}
	if status.Correction == nil || status.Correction.StopReason != "" || status.Correction.Round != 1 {
		t.Fatalf("correction = %+v", status.Correction)
	}
	if fix := f.turn(f.writer); !strings.Contains(fix.Task, "The check failed: make build, exit 1") {
		t.Fatalf("correction task:\n%s", fix.Task)
	}
	f.noTurn(f.reviewer)
}

// A correction round that changed nothing would fail the same check again:
// the loop stops, and the outcome still says the check failed and the review
// did not run.
func TestFailedCheckOfACorrectionThatChangedNothingStopsAsUnchangedCode(t *testing.T) {
	t.Parallel()
	script := &checkScript{answers: []sandbox.CommandRun{failedRun(1, "boom"), failedRun(1, "boom")}}
	f := startWithCheck(t, []string{"make build"}, reviewerWith(2), script)
	f.writer.reply <- "Nothing to change."
	original := f.wait(f.receipt.RequestID)

	f.turn(f.writer)
	f.writer.reply <- "Still nothing."
	f.wait(original.Correction.Rounds[1].WriterRequestID)

	root := f.wait(f.receipt.RequestID)
	if root.Correction == nil || root.Correction.StopReason != "unchanged code" || root.Correction.Round != 1 {
		t.Fatalf("correction = %+v", root.Correction)
	}
	if want := "stopped: unchanged code; the check failed, the review did not run"; root.CoordinatorResult(false).ReviewOutcome != want {
		t.Fatalf("review_outcome = %q, want %q", root.CoordinatorResult(false).ReviewOutcome, want)
	}
	f.noTurn(f.writer)
	f.noTurn(f.reviewer)
}

// A request that completes while a correction hold is pending is not
// reviewed on unchecked code: the check is recorded as skipped, with a
// reason, and no review starts. A submit stops a loop, so the hold is set by
// hand on an earlier request while the next one runs.
func TestRequestCompletingDuringACorrectionHoldIsSkippedNotReviewed(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, []string{"make build"}, ReviewerOptions{}, nil)
	f.edit("41")
	f.writer.reply <- "Built."
	f.wait(f.receipt.RequestID)

	second, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Also rename it.", Reviewer: reviewerWith(0),
		WorkerOwner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Check project"}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	f.turn(f.writer)
	calls := len(f.script.commands())

	f.mu.Lock()
	f.requests[f.receipt.RequestID].request.Correction = &CorrectionLoop{Limit: 1, StartsAt: time.Now().Add(time.Minute)}
	f.mu.Unlock()
	f.edit("43")
	f.writer.reply <- "Renamed."

	status := f.wait(second.RequestID)
	if status.Check == nil || status.Check.Status != checkSkipped || status.Check.Error == "" {
		t.Fatalf("check = %+v", status.Check)
	}
	if status.Review != nil || len(f.script.commands()) != calls {
		t.Fatalf("review %+v, commands run %d, want %d", status.Review, len(f.script.commands()), calls)
	}
	f.noTurn(f.reviewer)
}
