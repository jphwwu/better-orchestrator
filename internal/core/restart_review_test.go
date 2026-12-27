package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// restartAfterWork restarts the fixture's first request after its writer left
// "answer" in the worktree and returns the new request and the commit the
// worktree was on before the restart.
func (f *checkFixture) restartAfterWork(value string) (RestartResult, string) {
	f.Helper()
	gitFixture(f.T, f.checkout, "config", "user.name", "Fixture")
	gitFixture(f.T, f.checkout, "config", "user.email", "fixture@example.invalid")
	base := strings.TrimSpace(gitFixture(f.T, f.checkout, "rev-parse", "HEAD"))
	f.edit(value)

	result, err := f.RestartOwnedRequest(context.Background(), RestartInput{RequestID: f.receipt.RequestID, Model: "restart/model"},
		WorkerOwner{OwnerID: "owner", OwnerLabel: "Check project"})
	if err != nil || result.RequestID == "" || result.WIPCommit == "" {
		f.Fatalf("restart = %+v, %v", result, err)
	}
	return result, base
}

func (f *checkFixture) reviewedChanges(review string) string {
	f.Helper()
	contents, err := os.ReadFile(filepath.Join(review, "changes.json"))
	if err != nil {
		f.Fatal(err)
	}
	return string(contents)
}

func TestSuccessorThatChangesNothingStillGetsTheReviewOfTheWIPCommit(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, nil, reviewerWith(0), nil)
	result, base := f.restartAfterWork("done by the predecessor")
	f.turn(f.writer)
	f.noTurn(f.reviewer)

	f.writer.reply <- "The work was already done."
	status := f.wait(result.RequestID)

	if status.Status != completed || status.Review == nil {
		t.Fatalf("successor = %q, review %+v, want a review of the predecessor's work", status.Status, status.Review)
	}
	if status.Review.BaseCommit != base {
		t.Errorf("the review is against %s, want the predecessor's base %s", status.Review.BaseCommit, base)
	}
	review := f.turn(f.reviewer)
	if changes := f.reviewedChanges(review.Checkout); !strings.Contains(changes, `"committed": {`) || !strings.Contains(changes, `"answer"`) {
		t.Errorf("the review sees %s, want the WIP commit's file answer", changes)
	}
}

func TestSuccessorsChangesAreReviewedTogetherWithTheWIPCommit(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, nil, reviewerWith(0), nil)
	result, base := f.restartAfterWork("done by the predecessor")
	f.turn(f.writer)
	if err := os.WriteFile(filepath.Join(f.checkout, "extra"), []byte("added by the successor"), 0600); err != nil {
		t.Fatal(err)
	}

	f.writer.reply <- "Added the rest."
	status := f.wait(result.RequestID)

	if status.Review == nil || status.Review.BaseCommit != base {
		t.Fatalf("review = %+v, want one against the base %s", status.Review, base)
	}
	changes := f.reviewedChanges(f.turn(f.reviewer).Checkout)
	for _, want := range []string{`"committed": {`, `"answer"`, `"untracked": [`, `"extra"`} {
		if !strings.Contains(changes, want) {
			t.Errorf("the review does not contain %q: %s", want, changes)
		}
	}
}

func TestRestartOfAWriterWithoutChangesStillSkipsTheReviewAsUnchanged(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, nil, reviewerWith(0), nil)
	gitFixture(t, f.checkout, "config", "user.name", "Fixture")
	gitFixture(t, f.checkout, "config", "user.email", "fixture@example.invalid")

	result, err := f.RestartOwnedRequest(context.Background(), RestartInput{RequestID: f.receipt.RequestID, Model: "restart/model"},
		WorkerOwner{OwnerID: "owner", OwnerLabel: "Check project"})
	if err != nil || result.WIPCommit != "" {
		t.Fatalf("restart = %+v, %v", result, err)
	}
	f.turn(f.writer)
	f.writer.reply <- "Nothing to do."
	f.wait(result.RequestID)

	f.noTurn(f.reviewer)
}

func TestRestartDuringFollowUpRetainsReviewRequirements(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, "terms.md", "Use integer cents.", "Specify terms")
	f := startWithCheckIn(t, t.TempDir(), repo, []string{"true"}, ReviewerOptions{}, nil)
	f.writer.reply <- "Ready"
	f.wait(f.receipt.RequestID)
	send := func(task string) Receipt {
		t.Helper()
		next, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: task}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		f.turn(f.writer)
		return next
	}
	terms := send("Use the contract\nReview source: terms.md")
	commitTestFile(t, f.checkout, "price", "echo 700", "Apply terms")
	f.writer.reply <- "Done"
	f.wait(terms.RequestID)
	next := send("Apply the discount")
	successor, err := f.RestartOwnedRequest(t.Context(), RestartInput{RequestID: next.RequestID, Model: "restart/model"}, WorkerOwner{OwnerID: "owner"})
	if err != nil || successor.RequestID == "" {
		t.Fatalf("restart: %+v %v", successor, err)
	}
	f.turn(f.writer)
	f.writer.reply <- "Done"
	f.wait(successor.RequestID)
	changes := inspectChanges(t, f.Service, successor.RequestID, false)
	if changes.Acceptance.Ready || !changes.Acceptance.ReviewRequired || changes.Review != nil {
		t.Errorf("review obligation: %+v", changes.Acceptance)
	}
	r, err := f.StartIndependentReview(t.Context(), ReviewRequestInput{RequestID: successor.RequestID, Reviewer: reviewerWith(0)})
	if err != nil {
		t.Fatal(err)
	}
	req := f.turn(f.reviewer)
	source, err := os.ReadFile(filepath.Join(req.Checkout, "source-1.txt"))
	if err != nil || string(source) != "Use integer cents." || !strings.Contains(req.Task, "Use the contract") || strings.Count(req.Task, "Apply the discount") != 1 {
		t.Errorf("lost or repeated instructions: %q, source %q %v", req.Task, source, err)
	}
	f.reviewer.reply <- coveredClean
	f.wait(r.RequestID)
	f.stop()
	f.WaitForShutdown()
	restored := restartService(t, f.stateDir)
	got := inspectChanges(t, restored, successor.RequestID, false)
	if !got.Acceptance.Ready || !got.Acceptance.ReviewVerified {
		t.Fatalf("review after restore: %+v", got.Acceptance)
	}
}
