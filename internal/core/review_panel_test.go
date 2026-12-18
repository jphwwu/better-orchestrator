package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestReviewFollowsWriterInstructionsInOrder(t *testing.T) {
	t.Parallel()
	owner := WorkerOwner{OwnerID: "owner", OwnerLabel: "Layout"}
	s, run, first := questionService(t, owner)
	first.request.Task = "Build a tab."
	first.request.StartedAt = time.Now()
	respond := func(worker.QuestionAnswers) error { return nil }
	s.questionObserver(run, first).Pending("first", []worker.QuestionPrompt{{ID: "choice", Question: "Which title?"}}, respond, nil)
	if err := s.AnswerQuestion(first.request.Questions[0].ID, worker.QuestionAnswers{"choice": {"Reports"}}); err != nil {
		t.Fatal(err)
	}
	s.questionObserver(run, first).Pending("token", []worker.QuestionPrompt{{ID: "key", Question: "API key?", IsSecret: true}}, respond, nil)
	if err := s.AnswerQuestion(first.request.Questions[1].ID, worker.QuestionAnswers{"key": {"hunter-secret"}}); err != nil {
		t.Fatal(err)
	}
	first.request.Questions = append(first.request.Questions, Question{ID: "auto", State: "answered", AnsweredBy: questionAnsweredAutomatically,
		AnsweredAt: time.Now(), Prompts: []worker.QuestionPrompt{{ID: "lang", Question: "Which language?"}}, Answers: worker.QuestionAnswers{"lang": {"Go"}}})

	neverRan := s.newRequest(run.worker, "Discard the tab.", Coordinator, submission{}, ReviewerOptions{})
	defer neverRan.cancel()
	neverRan.request.Status, neverRan.request.FinishedAt = canceled, time.Now()
	addFixtureRequest(t, s, run, neverRan)

	next := s.newRequest(run.worker, "Use a folded section.", Coordinator, submission{}, ReviewerOptions{})
	defer next.cancel()
	next.request.StartedAt = time.Now()
	addFixtureRequest(t, s, run, next)
	s.questionObserver(run, next).Pending("second", []worker.QuestionPrompt{{ID: "open", Question: "Expanded initially?"}}, respond, nil)
	if err := s.AnswerOwnedQuestion(AnswerQuestionInput{RequestID: next.request.RequestID, Answers: worker.QuestionAnswers{"open": {"Collapsed"}}}, owner); err != nil {
		t.Fatal(err)
	}

	// A follow-up after the reviewed request belongs to a later review.
	after := s.newRequest(run.worker, "Later follow-up.", Coordinator, submission{}, ReviewerOptions{})
	defer after.cancel()
	after.request.StartedAt = time.Now()
	run.worker.RequestIDs = append(run.worker.RequestIDs, after.request.RequestID)
	s.requests[after.request.RequestID] = after

	panel := s.preparePanelLocked(run.worker, &next.request, ReviewerOptions{Runtime: RuntimeCodex}, &reviewSnapshot{})
	defer panel[0].active.cancel()
	task := panel[0].active.request.Task
	for _, absent := range []string{"hunter-secret", "API key?", "Which language?", "Discard the tab.", "Later follow-up."} {
		if strings.Contains(task, absent) {
			t.Errorf("reviewer task contains %q: %s", absent, task)
		}
	}
	for _, want := range []string{"Build a tab.", "overrides", "Which title?", "Reports", "overrides", "Use a folded section.", "overrides", "Expanded initially?", "Collapsed"} {
		before, after, ok := strings.Cut(task, want)
		if !ok {
			t.Fatalf("missing %q in remaining reviewer task %q", want, before)
		}
		task = after
	}
}

func TestReviewIncludesOnlyInstructionsTheWriterReceived(t *testing.T) {
	t.Parallel()
	s, run, first := questionService(t, WorkerOwner{})
	first.request.Task, first.request.Status = "Legacy task.", completed
	add := func(task, status string) *Request {
		r := s.newRequest(run.worker, task, Coordinator, submission{}, ReviewerOptions{})
		t.Cleanup(r.cancel)
		r.request.Status = status
		run.worker.RequestIDs = append(run.worker.RequestIDs, r.request.RequestID)
		s.requests[r.request.RequestID] = r
		return &r.request
	}
	add("Legacy partial work.", interrupted).Reply = "Partial reply."
	add("Interrupted in queue.", interrupted).FinishedAt = time.Now()
	add("Interrupted while working.", interrupted).StartedAt = time.Now()
	add("Start failed.", failed).FinishedAt = time.Now()
	retried := add("Run on retry.", failed)
	retried.FinishedAt = time.Now()
	retry := add(retried.Task, completed)
	retry.RetryOf, retry.StartedAt = retried.RequestID, time.Now()
	parent := add("Last instruction.", completed)
	parent.StartedAt = time.Now()

	panel := s.preparePanelLocked(run.worker, parent, ReviewerOptions{Runtime: RuntimeCodex}, &reviewSnapshot{})
	defer panel[0].active.cancel()
	task := panel[0].active.request.Task
	for _, skipped := range []string{"Interrupted in queue.", "Start failed."} {
		if strings.Contains(task, skipped) {
			t.Errorf("review includes %q", skipped)
		}
	}
	for _, want := range []string{"Legacy task.", "Legacy partial work.", "Interrupted while working.", "Run on retry.", "Last instruction."} {
		if strings.Count(task, want) != 1 {
			t.Errorf("want %q exactly once in the review", want)
		}
	}
}

func TestPanelReviewsTheSameRevisionInPrivateSnapshots(t *testing.T) {
	tests, correctness := reviewRuntime(), reviewRuntime()
	f := startPanel(t, tests, correctness, 0, 15*time.Minute)
	parent := f.original

	first, second := f.turn(tests), f.turn(correctness)
	if first.Checkout == second.Checkout {
		t.Fatal("panel members share a checkout")
	}
	second.ObserveModel("configured-review-model")
	f.edit("42")
	for focus, turn := range map[string]worker.Request{"tests": first, "correctness": second} {
		data, err := os.ReadFile(filepath.Join(turn.Checkout, "untracked-1"))
		if err != nil || string(data) != "41" || turn.Checkout == f.checkout || turn.Descriptor.Role != worker.ReadOnly || turn.Descriptor.AskApprovals ||
			!strings.Contains(turn.Task, focus) || !strings.Contains(turn.Task, "any actionable finding") || !strings.Contains(turn.Task, parent.Review.Revision.Changes) {
			t.Fatalf("%s reviewer: %q, %v, %s", focus, data, err, turn.Task)
		}
	}
	tests.reply <- actionableVerdict
	correctness.reply <- `{"verdict":"clean"}`
	foreign := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	for _, member := range parent.Review.Reviewers {
		f.wait(member.RequestID)
		if _, err := foreign.Status(member.RequestID); !errors.Is(err, ErrRequestNotFound) {
			t.Fatalf("foreign status: %v", err)
		}
		if _, err := foreign.Cancel(member.WorkerID, CancelOptions{}); !errors.Is(err, ErrWorkerNotFound) {
			t.Fatalf("foreign cancel: %v", err)
		}
	}
	changes := inspectChanges(t, f.Service, parent.RequestID, false)
	if changes.ReviewMatch != "stale" || changes.Review.Status != "findings" || len(changes.Review.Findings) != 1 || changes.Review.Findings[0].ReviewerRequestID != parent.Review.Reviewers[0].RequestID {
		t.Fatalf("stale panel = %+v, %s", changes.Review, changes.ReviewMatch)
	}
	for _, member := range parent.Review.Reviewers {
		child := f.wait(member.RequestID)
		if len(child.Review.Reviewers) != 2 || strings.Count(child.Reply, "Reviewed revision ") != 1 || !strings.Contains(child.Reply, "test/reviewer") ||
			!strings.Contains(child.Reply, "configured-review-model") || !strings.Contains(child.Reply, "correctness") || !strings.Contains(child.Reply, "Return 42.") {
			t.Fatalf("reviewer report: %s", child.Reply)
		}
	}
	for _, dir := range []string{first.Checkout, second.Checkout} {
		waitUntil(t, "snapshot cleanup", func() bool { _, err := os.Stat(dir); return errors.Is(err, os.ErrNotExist) })
	}
	if data, err := os.ReadFile(filepath.Join(f.checkout, "answer")); err != nil || string(data) != "42" {
		t.Fatalf("writer checkout: %s, %v", data, err)
	}
}

func startPanel(t *testing.T, tests scriptedReviewRuntime, correctness worker.Backend, rounds RoundLimit, timeout time.Duration, extra ...ReviewerSpec) *correctionFixture {
	t.Helper()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	s.reviewTimeout = timeout
	f := &correctionFixture{T: t, Service: s, writer: reviewRuntime()}
	s.backends.Register(worker.Codex, f.writer)
	s.backends.Register(worker.OpenCode, tests.withOpenCodeModelChecks())
	s.backends.Register(worker.ClaudeCode, correctness)
	f.input = StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Implement the answer", Reviewer: ReviewerOptions{CorrectionRounds: rounds, Reviewers: []ReviewerSpec{
		{Runtime: RuntimeOpenCode, Model: "test/reviewer", Focus: "tests"}, {Runtime: RuntimeClaudeCode, Focus: "correctness"},
	}}}
	f.input.Reviewer.Reviewers = append(f.input.Reviewer.Reviewers, extra...)
	receipt, err := s.Start(f.input)
	if err != nil {
		t.Fatal(err)
	}
	f.checkout = f.turn(f.writer).Checkout
	f.edit("41")
	f.writer.reply <- "done"
	f.original = f.wait(receipt.RequestID)
	if f.original.Review == nil || len(f.original.Review.Reviewers) != len(f.input.Reviewer.Reviewers) {
		t.Fatalf("wrong panel size: %+v", f.original.Review)
	}
	return f
}

func TestPanelRestartKeepsFinishedAndInterruptsUnfinishedReviewers(t *testing.T) {
	tests, correctness := reviewRuntime(), reviewRuntime()
	f := startPanel(t, tests, correctness, 1, 15*time.Minute)
	f.turn(tests)
	f.turn(correctness)
	tests.reply <- `{"verdict":"clean"}`
	f.wait(f.original.Review.Reviewers[0].RequestID)

	// Recover a copy of the durable records while the other reviewer still runs.
	dir := copyReviewRecords(t, f.stateDir)
	pending := f.original.Review.Reviewers[1]
	snapshot := filepath.Join(dir, ".review-"+pending.WorkerID)
	if err := os.Mkdir(snapshot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapshot, ".owned-by-"+pending.WorkerID), nil, 0600); err != nil {
		t.Fatal(err)
	}
	restored := restartService(t, dir)
	parent, err := restored.Status(f.original.RequestID)
	if err != nil || parent.Review.Status != "incomplete" || len(parent.Review.Reviewers) != 2 || parent.Correction.StopReason != interrupted ||
		parent.Review.Reviewers[0].Status != "clean" || !strings.Contains(parent.Review.Reviewers[1].Reason, interrupted) {
		t.Fatalf("recovered panel = %+v, loop = %+v, %v", parent.Review, parent.Correction, err)
	}
	if _, err := os.Stat(snapshot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovered snapshot: %v", err)
	}
}

type delayedStartupFailure struct {
	startupTestBackend
	release chan struct{}
}

func copyReviewRecords(t *testing.T, source string) string {
	t.Helper()
	dir := t.TempDir()
	records, err := filepath.Glob(filepath.Join(source, "request_*.json"))
	if err != nil {
		t.Fatal(err)
	}
	workers, err := filepath.Glob(filepath.Join(source, "worker.*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range append(records, workers...) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(path)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func (b delayedStartupFailure) Open(_ context.Context, startup context.Context, _ worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	select {
	case <-b.release:
		return nil, worker.OpenInfo{}, errors.New("runtime unavailable")
	case <-startup.Done():
		return nil, worker.OpenInfo{}, startup.Err()
	}
}

func TestLastReviewerStartupFailureStillAllowsCorrection(t *testing.T) {
	tests := reviewRuntime()
	backend := delayedStartupFailure{release: make(chan struct{})}
	f := startPanel(t, tests, backend, 1, 15*time.Minute)
	f.turn(tests)
	tests.reply <- actionableVerdict
	members := f.original.Review.Reviewers
	f.wait(members[0].RequestID)
	close(backend.release)
	result := f.wait(members[1].RequestID)
	if result.Correction.Round != 1 || result.Correction.StopReason != "" {
		t.Fatalf("correction depends on completion order: %+v", result.Correction)
	}
}

func TestExplicitPanelKeepsEarlierReviewersInHistory(t *testing.T) {
	tests, correctness := reviewRuntime(), reviewRuntime()
	f := startPanel(t, tests, correctness, 0, 15*time.Minute)
	f.turn(tests)
	f.turn(correctness)
	tests.reply <- actionableVerdict
	correctness.reply <- `{"verdict":"clean"}`
	for _, member := range f.original.Review.Reviewers {
		f.wait(member.RequestID)
	}
	f.edit("42")

	receipt, err := f.StartIndependentReview(t.Context(), ReviewRequestInput{RequestID: f.original.RequestID, Reviewer: f.input.Reviewer})
	if err != nil {
		t.Fatal(err)
	}
	f.turn(tests)
	f.turn(correctness)
	current := f.wait(f.original.RequestID)
	if current.Review.Reviewers[0].RequestID != receipt.RequestID || len(current.ReviewHistory) != 1 || current.ReviewHistory[0].Revision != f.original.Review.Revision {
		t.Fatalf("replacement lost review history: %+v", current)
	}
	tests.reply <- `{"verdict":"clean"}`
	correctness.reply <- `{"verdict":"clean"}`
	for _, member := range current.Review.Reviewers {
		f.wait(member.RequestID)
	}

	restarted := restartService(t, f.stateDir)
	prior, err := restarted.Status(f.original.Review.Reviewers[1].RequestID)
	if err != nil || len(prior.Review.Reviewers) != 2 || prior.Review.Status != "findings" || prior.Review.Revision != f.original.Review.Revision {
		t.Fatalf("historical reviewer points to the wrong panel: %+v, %v", prior.Review, err)
	}
	latest, err := restarted.Status(receipt.RequestID)
	if err != nil || latest.Review.Status != "clean" || len(latest.Review.Reviewers) != 2 {
		t.Fatalf("restored replacement: %+v, %v", latest.Review, err)
	}
}

func TestPanelTimeoutPreventsCleanVerdict(t *testing.T) {
	tests, correctness := reviewRuntime(), reviewRuntime()
	f := startPanel(t, tests, correctness, 0, time.Second, ReviewerSpec{Runtime: RuntimeCodex})
	f.turn(tests)
	f.turn(correctness)
	third := f.turn(f.writer)
	if third.Descriptor.Role != worker.ReadOnly || !strings.Contains(third.Task, "focus: general") {
		t.Fatalf("default reviewer: %s", third.Task)
	}
	tests.reply <- `{"verdict":"clean"}`
	f.writer.reply <- `{"verdict":"clean"}`
	for _, member := range f.original.Review.Reviewers {
		f.wait(member.RequestID)
	}
	result := f.wait(f.original.RequestID).Review
	if result.Status != "incomplete" || result.Reviewers[0].Status != "clean" || result.Reviewers[2].Status != "clean" || !strings.Contains(result.Reviewers[1].Reason, "timed out") {
		t.Fatalf("panel timeout = %+v", result)
	}
}

func TestPanelStartupFailurePreservesOtherFindings(t *testing.T) {
	tests := reviewRuntime()
	f := startPanel(t, tests, startupTestBackend{err: errors.New("missing runtime")}, 1, 15*time.Minute)
	f.turn(tests)
	members := f.original.Review.Reviewers
	f.wait(members[1].RequestID)
	tests.reply <- actionableVerdict
	result := f.wait(members[0].RequestID)
	if result.Correction.Round != 1 || len(result.Review.Reviewers) != 2 || result.Review.Status != "findings" || result.Review.Reviewers[1].Status != "incomplete" ||
		!strings.Contains(result.Review.Reviewers[1].Reason, "missing runtime") {
		t.Fatalf("panel after failed start: %+v, %+v", result.Review, result.Correction)
	}
	fix := f.turn(f.writer)
	if !strings.Contains(fix.Task, members[0].RequestID) {
		t.Fatalf("unattributed correction: %s", fix.Task)
	}
}

func TestCorrectionWaitsForAndRepeatsTheWholePanel(t *testing.T) {
	tests, correctness := reviewRuntime(), reviewRuntime()
	f := startPanel(t, tests, correctness, 1, 15*time.Minute)
	first, second := f.turn(tests), f.turn(correctness)
	before := f.original.Review
	tests.reply <- actionableVerdict
	pending := f.wait(before.Reviewers[0].RequestID)
	if pending.Correction.Round != 0 || f.wait(f.original.RequestID).Review.Status != "pending" {
		t.Fatal("correction started before all reviewers finished")
	}
	correctness.reply <- actionableVerdict
	verdict := f.wait(before.Reviewers[1].RequestID)
	fix := f.turn(f.writer)
	if strings.Count(fix.Task, "Return 42.") != 2 || !strings.Contains(fix.Task, before.Reviewers[0].RequestID) ||
		!strings.Contains(fix.Task, before.Reviewers[1].RequestID) {
		t.Fatalf("panel findings lost: %s", fix.Task)
	}
	f.edit("42")
	f.writer.reply <- "fixed"
	after := f.wait(verdict.Correction.current().WriterRequestID).Review
	if after == nil || len(after.Reviewers) != 2 || after.Revision == before.Revision {
		t.Fatalf("second review = %+v", after)
	}
	if f.turn(tests).Checkout == first.Checkout || f.turn(correctness).Checkout == second.Checkout {
		t.Fatal("second panel reused a reviewer's checkout")
	}
	tests.reply <- `{"verdict":"clean"}`
	correctness.reply <- `{"verdict":"clean"}`
	for _, member := range after.Reviewers {
		f.wait(member.RequestID)
	}
	if got := f.wait(f.original.RequestID).Correction.StopReason; got != "clean" {
		t.Fatalf("stop reason = %q", got)
	}
}

func TestPanelChecksEveryReviewerBeforeStarting(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	s.backends.Register(worker.OpenCode, reviewRuntime().withOpenCodeModelChecks())
	repository := initStartupTestRepository(t)
	valid := ReviewerSpec{Runtime: RuntimeCodex}
	for _, opts := range []ReviewerOptions{
		{Reviewers: []ReviewerSpec{valid, valid, valid, valid}}, {Reviewers: []ReviewerSpec{valid, {Runtime: RuntimeCodex, Focus: "invalid"}}},
		{Runtime: RuntimeCodex, Reviewers: []ReviewerSpec{valid}}, {Reviewers: []ReviewerSpec{valid, {Runtime: RuntimeOpenCode, Model: "local/absent"}}},
		{Reviewers: []ReviewerSpec{valid, {Runtime: RuntimeOpenCode, Model: "local/test", Effort: "other"}}},
	} {
		if _, err := s.Start(StartInput{Task: "Write", Repository: repository, Role: writing, Reviewer: opts}); err == nil || len(s.List().Workers) != 0 {
			t.Fatalf("admitted invalid panel %+v, %v", opts, err)
		}
	}
}

// A retry that failed before its start does not hide that an earlier run
// already delivered the task.
func TestReviewCountsATaskOnceWhenARetryFailedBeforeItsStart(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		originalRan bool
	}{
		{"the original ran", true},
		{"no earlier run started", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, run, original := questionService(t, WorkerOwner{})
			original.request.Task, original.request.Status = "Build a tab.", failed
			original.request.StartedAt, original.request.FinishedAt = time.Time{}, time.Now()
			if tt.originalRan {
				original.request.StartedAt = time.Now()
			}
			previous := &original.request
			retry := func(status string) *Request {
				r := s.newRequest(run.worker, previous.Task, User, submission{}, ReviewerOptions{})
				t.Cleanup(r.cancel)
				r.request.Status, r.request.RetryOf, r.request.FinishedAt = status, previous.RequestID, time.Now()
				run.worker.RequestIDs = append(run.worker.RequestIDs, r.request.RequestID)
				s.requests[r.request.RequestID] = r
				previous = &r.request
				return previous
			}
			retry(failed)
			retry(failed)
			last := retry(completed)
			last.StartedAt = time.Now()

			task, later := s.reviewTaskLocked(run.worker, *last)
			if task != "Build a tab." || later {
				t.Fatalf("review task = %q, later instruction = %t; want the task once and no later instruction", task, later)
			}
		})
	}
}

// A damaged record whose retry points at itself must not hold the service.
func TestReviewTaskEndsForARetryThatPointsAtItself(t *testing.T) {
	t.Parallel()
	s, run, broken := questionService(t, WorkerOwner{})
	broken.request.Task, broken.request.Status = "Build a tab.", failed
	broken.request.StartedAt, broken.request.FinishedAt = time.Time{}, time.Now()
	broken.request.RetryOf = broken.request.RequestID
	last := s.newRequest(run.worker, "Build a tab.", User, submission{}, ReviewerOptions{})
	t.Cleanup(last.cancel)
	last.request.Status, last.request.RetryOf, last.request.StartedAt = completed, broken.request.RequestID, time.Now()
	run.worker.RequestIDs = append(run.worker.RequestIDs, last.request.RequestID)
	s.requests[last.request.RequestID] = last

	if task, later := s.reviewTaskLocked(run.worker, last.request); task != "Build a tab." || later {
		t.Fatalf("review task = %q, later instruction = %t", task, later)
	}
}
