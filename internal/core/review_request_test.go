package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestReviewAndTestApplicabilityFollowTheirOwnRevisions(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	writer, reviewer := reviewRuntime(), reviewRuntime()
	s.backends.Register(worker.Codex, writer)
	s.backends.Register(worker.OpenCode, reviewer)
	options := ReviewerOptions{Runtime: RuntimeOpenCode}
	original, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing,
		Task: "Implement original task", WorkerOwner: WorkerOwner{OwnerID: "owner"}, Reviewer: options})
	if err != nil {
		t.Fatal(err)
	}

	await := func(id string) Request {
		t.Helper()
		s.mu.Lock()
		done := s.requests[id].done
		s.mu.Unlock()
		<-done
		result, err := s.Status(id)
		if err != nil || result.Status != completed {
			t.Fatalf("request %s: %+v, %v", id, result, err)
		}
		return result.Request
	}
	check := func(id, testMatch, reviewMatch string) RequestChanges {
		t.Helper()
		result := inspectChanges(t, s, id, false)
		if result.Test == nil || result.Test.Match != testMatch || result.Review == nil || result.ReviewMatch != reviewMatch {
			t.Fatalf("test %+v, review %+v (%s), worktree %+v", result.Test, result.Review, result.ReviewMatch, result.Worktree)
		}
		return result
	}
	observeTest := func(request worker.Request, code int) {
		update := runtime.ToolUpdate{TurnID: "turn", ItemID: "test", Kind: "exec", Call: "go test ./...", Status: toolRunning}
		request.ObserveTool(update)
		update.Status, update.ExitCode = completed, &code
		if code != 0 {
			update.Status = failed
		}
		request.ObserveTool(update)
	}

	write := <-writer.started
	save := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(write.Checkout, "source"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		if _, err := gitOutput(t.Context(), write.Checkout, args...); err != nil {
			t.Fatal(err)
		}
	}
	save("original")
	observeTest(write, 1)
	writer.reply <- "implementation done"
	first := await(original.RequestID)
	read := <-reviewer.started
	reviewer.reply <- coveredClean
	await(first.Review.ReviewerRequestID)
	initial := check(original.RequestID, "verified", "verified")
	if initial.Test.Result != "failed" || initial.Review.Status != "clean" {
		t.Fatalf("applicability replaced the verdicts: %+v", initial)
	}

	git("add", "source")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Commit reviewed files")
	afterCommit := check(original.RequestID, "verified", "verified")

	save("same HEAD edit")
	edited := check(original.RequestID, "stale", "stale")
	if edited.Worktree.Revision.Head != afterCommit.Worktree.Revision.Head || edited.Review.Revision != initial.Review.Revision {
		t.Fatalf("same-HEAD edit replaced the reviewed revision: %+v", edited)
	}
	git("add", "source")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "New revision")
	committed := check(original.RequestID, "stale", "stale")
	if committed.Worktree.Revision.Head == edited.Worktree.Revision.Head {
		t.Fatal("worktree HEAD did not change")
	}

	rerun, err := s.Submit(SubmitInput{WorkerID: original.WorkerID, Task: "Rerun the tests"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	observeTest(<-writer.started, 0)
	writer.reply <- "tests rerun"
	await(rerun.RequestID)
	latest := check(rerun.RequestID, "verified", "stale")
	if latest.Test.RequestID != rerun.RequestID || latest.Test.Result != "passed" ||
		latest.Review.WriterRequestID != original.RequestID || latest.Review.ReviewerRequestID != initial.Review.ReviewerRequestID {
		t.Fatalf("test rerun replaced the review or its source: %+v", latest)
	}
	check(original.RequestID, "stale", "stale")

	input := ReviewRequestInput{RequestID: original.RequestID, Reviewer: options}
	replacement, err := s.StartIndependentReview(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartIndependentReview(t.Context(), input); err == nil || !strings.Contains(err.Error(), "already pending") {
		t.Fatalf("concurrent second review: %v", err)
	}
	fresh := <-reviewer.started
	if fresh.Checkout == read.Checkout || !strings.Contains(fresh.Task, first.Task) {
		t.Fatalf("explicit review did not use a new snapshot of the original task: %+v", fresh)
	}
	pending := check(rerun.RequestID, "verified", "unverified")
	if pending.Review.Status != "pending" || pending.Review.Revision != latest.Worktree.Revision ||
		len(pending.ReviewHistory) != 1 || pending.ReviewHistory[0].ReviewerRequestID != initial.Review.ReviewerRequestID {
		t.Fatalf("replacement lost review history: %+v", pending)
	}
	reviewer.reply <- withCoverage + `{"verdict":"findings","findings":[{"message":"Check error handling"}]}`
	await(replacement.RequestID)
	current := check(rerun.RequestID, "verified", "verified")
	if current.Review.Status != "findings" || current.Review.ReviewerRequestID != replacement.RequestID {
		t.Fatalf("explicit result missing: %+v", current.Review)
	}

	save("unstaged edit")
	unstaged := check(rerun.RequestID, "stale", "stale")
	if unstaged.Worktree.Revision.Head != current.Worktree.Revision.Head || len(unstaged.Worktree.Unstaged.Files) != 1 {
		t.Fatalf("unstaged edit: %+v", unstaged.Worktree)
	}
	git("add", "source")
	save("same HEAD edit")
	staged := check(rerun.RequestID, "verified", "verified")
	if staged.Worktree.Revision.Head != current.Worktree.Revision.Head || len(staged.Worktree.Staged.Files) != 1 {
		t.Fatalf("staged edit: %+v", staged.Worktree)
	}
	git("restore", "--staged", "--", "source")
	check(rerun.RequestID, "verified", "verified")

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	bundle, err := s.WaitAnyBundle(ctx, "owner", "", 0)
	replies := bundle.Statuses
	if err != nil || len(replies) != 4 {
		t.Fatalf("inspection consumed a reply or changed ownership: %+v, %v", replies, err)
	}
	for _, reply := range replies {
		if reply.ResultRead {
			t.Fatalf("inspection marked %s read", reply.RequestID)
		}
	}

	restored := restartService(t, s.stateDir)
	recovered := inspectChanges(t, restored, rerun.RequestID, false)
	if recovered.ReviewMatch != "verified" || recovered.Review.Status != "findings" || len(recovered.ReviewHistory) != 1 ||
		recovered.ReviewHistory[0].Status != "clean" || recovered.ReviewHistory[0].Revision != initial.Review.Revision {
		t.Fatalf("review history after restart: %+v", recovered)
	}
	if _, err := restored.StartIndependentReview(t.Context(), ReviewRequestInput{RequestID: "unknown", Reviewer: options}); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("unknown request: %v", err)
	}
}

func TestReviewMatchRequiresCompleteRecordedEvidence(t *testing.T) {
	t.Parallel()
	current := RequestRevision{Head: "head", Changes: "hash"}
	for _, review := range []*Review{
		nil,
		{Status: "clean"},
		{Status: "findings", Revision: RequestRevision{Head: "head", Changes: "hash", Unavailable: true}},
		{Status: "clean", Revision: current, CaptureError: "patch truncated"},
		{Status: "pending", Revision: current},
		{Status: "incomplete", Revision: current},
	} {
		if match := review.MatchRevision(current); match != "unverified" {
			t.Errorf("review %+v reported %s", review, match)
		}
	}
}
