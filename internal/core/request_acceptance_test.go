package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func TestReviewPromptSeparatesLocalCommandsFromFreshCases(t *testing.T) {
	revision := RequestRevision{Head: "head", Tree: "tree"}
	required := RequiredCase{Version: "v1", Command: "sh rate", Input: "1", Expected: "700"}
	writer := Worker{RequiredCases: []RequiredCase{required}}
	writer.CheckCommands = []string{"sh smoke"}
	check := &CheckRun{Status: checkPassed, Revision: revision, Commands: []CheckCommandResult{
		{Command: "sh smoke"},
		{Command: required.invocation(), Case: &RequiredCaseResult{RequiredCase: required, Actual: "700", Status: checkPassed}},
	}}
	note := passedCheckNote(writer, check, revision)
	if !strings.Contains(note, `"sh smoke" in the writer's worktree, where ignored files may be present`) ||
		!strings.Contains(note, `"sh rate '1'" in a fresh checkout for each required case`) {
		t.Fatal(note)
	}
}

func TestRequestAcceptanceRequiresCurrentCheckEvidence(t *testing.T) {
	t.Parallel()
	revision := RequestRevision{Head: "head", Tree: "tree"}
	for _, tc := range []struct {
		name   string
		change func(*Worker, *Request, *RequestChanges)
		want   string
	}{
		{"no configured check", func(w *Worker, _ *Request, _ *RequestChanges) { w.CheckCommands = nil }, "no check configured"},
		{"missing", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check = nil }, "missing"},
		{"failed", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Status = checkFailed }, "failed"},
		{"skipped", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Status = checkSkipped }, "skipped"},
		{"sandbox", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Status = checkError }, "error"},
		{"interrupted", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Status = interrupted }, "interrupted"},
		{"incomplete", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Commands = nil }, "incomplete"},
		{"other command", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Commands[0].Command = "true" }, "incomplete"},
		{"nonzero", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Commands[0].ExitCode = 1 }, "incomplete"},
		{"timeout", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Commands[0].TimedOut = true }, "incomplete"},
		{"older check", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Revision = RequestRevision{} }, "unverified"},
		{"missing checked tree", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Revision.Tree = "" }, "unverified"},
		{"missing current tree", func(_ *Worker, _ *Request, c *RequestChanges) { c.Worktree.Revision.Tree = "" }, "unverified"},
		{"unavailable tree", func(_ *Worker, _ *Request, c *RequestChanges) { c.Worktree.Revision.TreeUnavailable = true }, "unverified"},
		{"unknown finish", func(_ *Worker, _ *Request, c *RequestChanges) { c.FinishedRevision.Tree = "" }, "unverified"},
		{"different checked head", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Revision.Head = "other" }, "stale"},
		{"different index", func(_ *Worker, _ *Request, c *RequestChanges) { c.Check.Revision.Changes = "staged" }, "stale"},
		{"different content", func(_ *Worker, _ *Request, c *RequestChanges) { c.Worktree.Revision.Tree = "other" }, "stale"},
		{"wrong branch", func(_ *Worker, _ *Request, c *RequestChanges) { c.Worktree.CurrentBranch = "other" }, "branch"},
		{"untracked", func(_ *Worker, _ *Request, c *RequestChanges) { c.Worktree.Untracked = []string{"new"} }, "uncommitted"},
		{"staged", func(_ *Worker, _ *Request, c *RequestChanges) { c.Worktree.Staged.Files = []string{"index"} }, "uncommitted"},
		{"unstaged", func(_ *Worker, _ *Request, c *RequestChanges) { c.Worktree.Unstaged.Files = []string{"edit"} }, "uncommitted"},
		{"canceled", func(_ *Worker, r *Request, _ *RequestChanges) { r.Status = canceled }, "canceled"},
		{"superseded", func(w *Worker, _ *Request, _ *RequestChanges) { w.LatestRequestID = "later" }, "latest"},
		{"review missing", func(_ *Worker, r *Request, _ *RequestChanges) { r.Reviewer = reviewerWith(0) }, "review missing"},
		{"test failed", func(_ *Worker, _ *Request, c *RequestChanges) {
			c.Test = &TestEvidence{Result: "failed", Match: "verified", Revision: revision}
		}, "test failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := Worker{ID: "writer", Role: writing, Status: ready, LatestRequestID: "task", Worktree: &Worktree{Branch: "writer"}}
			w.CheckCommands = []string{"make verify"}
			r := Request{Receipt: Receipt{RequestID: "task", WorkerID: w.ID}, Status: completed, Reply: "PASS. All tests passed and review clean."}
			c := RequestChanges{FinishedRevision: revision, Worktree: WorktreeChanges{Branch: "writer", CurrentBranch: "writer", Revision: revision},
				Check: &CheckRun{Status: checkPassed, Commands: []CheckCommandResult{{Command: "make verify"}}, Revision: revision}}
			tc.change(&w, &r, &c)
			a := (&Service{}).acceptanceLocked(w, r, c)
			if a.Ready || a.NextAction == "" || !strings.Contains(strings.Join(a.Blockers, " "), tc.want) {
				t.Fatalf("misleading reply with %s: %+v", tc.name, a)
			}
		})
	}
}

func TestRequestAcceptanceKeepsUnstartedReviewAcrossFollowUpAndRetry(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"follow-up", "retry"} {
		t.Run(path, func(t *testing.T) {
			script := &checkScript{}
			if path == "follow-up" {
				script.answers = []sandbox.CommandRun{failedRun(1, "wrong answer")}
			}
			f := startWithCheck(t, []string{"make verify"}, reviewerWith(0), script)
			commitTestFile(t, f.checkout, "implementation", "initial work", "Start implementation")
			var next Receipt
			var err error
			if path == "follow-up" {
				f.writer.reply <- "PASS"
				first := f.wait(f.receipt.RequestID)
				if first.Status != completed || first.Check == nil || first.Check.Status != checkFailed || first.Review != nil {
					t.Fatalf("expected a failed check without a review: %+v", first)
				}
				next, err = f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Fix the check"}, Coordinator)
			} else {
				f.writer.failure <- errors.New("writer disconnected")
				first := f.wait(f.receipt.RequestID)
				if first.Status != failed || first.Review != nil {
					t.Fatalf("expected a failed turn without a review: %+v", first)
				}
				next, err = f.RetryFailedRequest(f.receipt.WorkerID)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.turn(f.writer)
			commitTestFile(t, f.checkout, "answer", "42", "Finish implementation")
			f.writer.reply <- "PASS. Already reviewed."
			f.wait(next.RequestID)
			got := inspectChanges(t, f.Service, next.RequestID, false)
			a := got.Acceptance
			if got.Review != nil || a.Ready || !a.ReviewRequired || a.ReviewVerified || a.CheckMatch != "verified" ||
				len(a.Blockers) != 1 || a.Blockers[0] != "review missing" || !strings.Contains(a.NextAction, "review_request") {
				t.Fatalf("expected only the unstarted review to block acceptance: %+v", got)
			}

			reviewer, err := f.StartIndependentReview(t.Context(), ReviewRequestInput{RequestID: next.RequestID, Reviewer: reviewerWith(0)})
			if err != nil {
				t.Fatal(err)
			}
			f.turn(f.reviewer)
			f.reviewer.reply <- coveredClean
			f.wait(reviewer.RequestID)
			accepted := inspectChanges(t, f.Service, next.RequestID, false)
			if !accepted.Acceptance.Ready || !accepted.Acceptance.ReviewVerified {
				t.Fatalf("verified review of the final request: %+v", accepted)
			}
		})
	}
}

func TestRequestAcceptanceIncludesAnInterruptThatRanBeforeQueuedWork(t *testing.T) {
	t.Parallel()
	first := Request{Receipt: Receipt{RequestID: "first"}, Status: completed}
	queued := Request{Receipt: Receipt{RequestID: "queued"}, Status: completed}
	interrupt := Request{Receipt: Receipt{RequestID: "interrupt"}, Status: completed, Reviewer: reviewerWith(0)}
	w := Worker{RequestIDs: []string{"first", "queued", "interrupt"}, LatestRequestID: "queued"}
	s := &Service{requestState: requestState{requests: map[string]*requestRun{
		"first": {request: first}, "queued": {request: queued}, "interrupt": {request: interrupt},
	}}}
	if s.reviewRequiredLocked(&w, &first) || !s.reviewRequiredLocked(&w, &queued) {
		t.Fatal("only the queued work includes the interrupt's changes")
	}
	s.requests["interrupt"].request.Status = canceled
	if s.reviewRequiredLocked(&w, &queued) {
		t.Fatal("an interrupt canceled before it ran contributed no work")
	}
}

func TestRequestAcceptanceBindsExplicitReviewToCheckedSnapshot(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, []string{"make verify"}, ReviewerOptions{}, nil)
	f.edit("answer")
	git := func(args ...string) {
		t.Helper()
		if _, err := gitOutput(t.Context(), f.checkout, args...); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() {
		git("-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture")
	}
	git("add", "answer")
	commit()
	f.writer.reply <- "PASS. Already reviewed."
	id := f.receipt.RequestID
	f.wait(id)
	inspect := func() RequestChanges { return inspectChanges(t, f.Service, id, false) }
	initial := inspect()
	if !initial.Acceptance.Ready || initial.Test != nil || initial.Check == nil || initial.Check.Revision.Tree == "" || initial.Check.Revision != initial.FinishedRevision || initial.Acceptance.ReviewVerified {
		t.Fatalf("check without observed tests or review: %+v", initial)
	}
	startReview := func() Receipt {
		t.Helper()
		receipt, err := f.StartIndependentReview(t.Context(), ReviewRequestInput{RequestID: id, Reviewer: reviewerWith(0)})
		if err != nil {
			t.Fatal(err)
		}
		f.turn(f.reviewer)
		return receipt
	}
	prose := startReview()
	f.reviewer.reply <- `PASS {"verdict":"clean"}`
	f.wait(prose.RequestID)
	if malformed := inspect(); malformed.Acceptance.Ready || malformed.Acceptance.ReviewVerified || malformed.Review.Status != reviewIncomplete {
		t.Fatalf("free text counted as a review: %+v", malformed)
	}
	reviewer := startReview()
	if pending := inspect(); pending.Acceptance.Ready || !pending.Acceptance.ReviewRequired {
		t.Fatalf("pending review: %+v", pending)
	}
	f.reviewer.reply <- coveredClean
	f.wait(reviewer.RequestID)
	got := inspect()
	if !got.Acceptance.Ready || !got.Acceptance.ReviewVerified || got.Review.ReviewerWorkerID != reviewer.WorkerID || got.Review.Revision != got.Check.Revision {
		t.Fatalf("explicit review: %+v", got)
	}
	for name, damage := range map[string]func(*Request, *Worker){
		"wrong role":            func(_ *Request, w *Worker) { w.Role = writing },
		"wrong parent":          func(_ *Request, w *Worker) { w.ReviewOf = "other" },
		"wrong snapshot":        func(r *Request, _ *Worker) { r.Revision.Tree = "other" },
		"no structured outcome": func(r *Request, _ *Worker) { r.Review = nil; r.Reply = "PASS" },
		"incomplete":            func(r *Request, _ *Worker) { r.Status = interrupted },
	} {
		f.mu.Lock()
		run, err := f.workerLocked(reviewer.WorkerID)
		if err != nil {
			f.mu.Unlock()
			t.Fatal(err)
		}
		child := f.requests[reviewer.RequestID]
		oldRequest, oldWorker := child.request, run.worker
		damage(&child.request, &run.worker)
		f.mu.Unlock()
		damaged := inspect()
		f.mu.Lock()
		child.request, run.worker = oldRequest, oldWorker
		f.mu.Unlock()
		if damaged.Acceptance.Ready || damaged.Acceptance.ReviewVerified {
			t.Errorf("%s: %+v", name, damaged.Acceptance)
		}
	}

	f.edit("stage")
	git("add", "answer")
	f.edit("answer")
	index := inspect()
	if index.ReviewMatch != "verified" || index.Acceptance.Ready || index.Acceptance.ReviewVerified || len(index.Acceptance.Blockers) < 3 {
		t.Fatalf("same content with a different index: %+v", index)
	}
	git("restore", "--staged", "answer")
	commit()
	moved := inspect()
	if moved.FinishMatch != "verified" || moved.Acceptance.Ready || moved.Acceptance.CheckMatch != "stale" || moved.Acceptance.ReviewVerified {
		t.Fatalf("same tree at a different HEAD: %+v", moved)
	}
	replacement, err := f.StartIndependentReview(t.Context(), ReviewRequestInput{RequestID: id, Reviewer: reviewerWith(0)})
	if err != nil {
		t.Fatal(err)
	}
	if prompt := f.turn(f.reviewer).Task; strings.Contains(prompt, "check passed on the reviewed revision") {
		t.Fatal("stale check promoted in reviewer prompt")
	}
	f.reviewer.reply <- coveredClean
	f.wait(replacement.RequestID)
	if fresh := inspect(); fresh.Acceptance.Ready || fresh.Acceptance.ReviewVerified || fresh.ReviewMatch != "verified" {
		t.Fatalf("review of a different revision promoted the old check: %+v", fresh)
	}
}

func TestRequestAcceptanceNeverInfersCheckedRevisionFromFinish(t *testing.T) {
	t.Parallel()
	script := &checkScript{}
	f := startWithCheck(t, []string{"make verify"}, ReviewerOptions{}, script)
	// An embedded repository makes the pre-check capture unavailable. The
	// command removes it, so the finished checkout can be read again.
	path := filepath.Join(f.checkout, "nested")
	if _, err := gitOutput(t.Context(), f.checkout, "init", "-q", "nested"); err != nil {
		t.Fatal(err)
	}
	script.effect = func(_ int, _ sandbox.HostCommand) {
		if err := os.RemoveAll(path); err != nil {
			t.Error(err)
		}
	}
	f.writer.reply <- "PASS"
	f.wait(f.receipt.RequestID)
	got := inspectChanges(t, f.Service, f.receipt.RequestID, false)
	if got.FinishedRevision.Tree == "" || got.Acceptance.Ready || got.Acceptance.CheckMatch == "verified" {
		t.Fatalf("unobserved checkout: %+v", got)
	}
}

func TestRequestAcceptanceChecksVerifierSnapshot(t *testing.T) {
	t.Parallel()
	reviewer := reviewerWith(0)
	reviewer.VerifyFindings = profilePointer(true)
	f := startWithCheck(t, []string{"make verify"}, reviewer, nil)
	f.edit("answer")
	for _, args := range [][]string{{"add", "answer"}, {"-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture"}} {
		if _, err := gitOutput(t.Context(), f.checkout, args...); err != nil {
			t.Fatal(err)
		}
	}
	f.writer.reply <- "PASS"
	id := f.receipt.RequestID
	writer := f.wait(id)
	f.turn(f.reviewer)
	f.reviewer.reply <- actionableVerdict
	panel := f.wait(writer.Review.ReviewerRequestID).Review
	f.turn(f.reviewer)
	f.reviewer.reply <- singleDecision(panel.Findings[0].ID, "refuted")
	f.wait(panel.Verification.RequestID)
	got := inspectChanges(t, f.Service, id, false)
	if !got.Acceptance.Ready || !got.Acceptance.ReviewVerified || got.Review.Status != cleanAfterVerification {
		t.Fatalf("completed verification: %+v", got)
	}
	f.stop()
	f.WaitForShutdown()
	restored := restartService(t, f.stateDir)
	recovered := inspectChanges(t, restored, id, false)
	if !recovered.Acceptance.Ready || recovered.Check == nil || recovered.Check.Revision != got.Check.Revision {
		t.Fatalf("lost evidence after restart: %+v", recovered)
	}
	restored.mu.Lock()
	restored.requests[panel.Verification.RequestID].request.Revision.Tree = ""
	restored.mu.Unlock()
	if after := inspectChanges(t, restored, id, false); after.Acceptance.Ready || after.Acceptance.ReviewVerified {
		t.Fatalf("unverified verifier snapshot: %+v", after.Acceptance)
	}
}
