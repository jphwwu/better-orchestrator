package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/reviewtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Only designated fixture replies ask for citations. Bare verdicts and
// malformed responses go through unchanged.
const withCoverage = "fixture coverage: "
const coveredClean = withCoverage + `{"verdict":"clean"}`

func fixtureReview(dir, reply string) string {
	raw, ok := strings.CutPrefix(reply, withCoverage)
	if !ok {
		return reply
	}
	text, err := reviewtest.Cover(dir, raw)
	if err != nil {
		panic(err)
	}
	return text
}

type scriptedReviewRuntime struct {
	silenceBackend
	started chan worker.Request
	reply   chan string
	failure chan error
}

type describedReviewFixture struct {
	scriptedReviewRuntime
	worker.Describer
}

func (r scriptedReviewRuntime) withCodexDescription() describedReviewFixture {
	return describedReviewFixture{r, &codex.Backend{}}
}

type openCodeReviewFixture struct {
	scriptedReviewRuntime
	worker.ModelCheckSupport
}

func (r scriptedReviewRuntime) withOpenCodeModelChecks() openCodeReviewFixture {
	return openCodeReviewFixture{r, opencode.Backend{}}
}

func (scriptedReviewRuntime) ValidateModel(_ context.Context, _ string, _ []string, settings worker.ModelSettings) error {
	if settings.Model != "local/test" && settings.Model != "test/reviewer" {
		return errors.New("unknown fixture model")
	}
	if settings.Effort != "" && settings.Effort != "high" {
		return errors.New("unsupported fixture effort")
	}
	return nil
}

func TestOpenCodeReviewerSettingsCheckedBeforeAdmission(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	writer, reviewer := reviewRuntime(), reviewRuntime()
	s.backends.Register(worker.Codex, writer)
	s.backends.Register(worker.OpenCode, reviewer.withOpenCodeModelChecks())
	input := StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Write source"}
	invalid := ReviewerOptions{Runtime: RuntimeOpenCode, Model: "local/test", Effort: "other"}
	input.Reviewer = invalid
	if _, err := s.Start(input); err == nil || !strings.Contains(err.Error(), "unsupported fixture effort") || len(s.requests) != 0 {
		t.Fatalf("start accepted invalid settings or recorded work: %v", err)
	}

	input.SubmissionID = "reviewed-task"
	input.Reviewer = ReviewerOptions{Runtime: RuntimeOpenCode, Model: "local/test", Effort: "high"}
	receipt, err := s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	<-writer.started
	writer.reply <- "done"
	if _, err := s.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Follow-up", Reviewer: invalid}, Coordinator); err == nil || !strings.Contains(err.Error(), "unsupported fixture effort") {
		t.Fatalf("follow-up reviewer settings: %v", err)
	}
	if _, err := s.StartIndependentReview(t.Context(), ReviewRequestInput{RequestID: receipt.RequestID, Reviewer: invalid}); err == nil || !strings.Contains(err.Error(), "unsupported fixture effort") {
		t.Fatalf("standalone reviewer settings: %v", err)
	}
	if len(s.requests) != 1 || s.requests[receipt.RequestID].request.Review != nil {
		t.Fatal("invalid review changed request history")
	}

	// Replaying an accepted submission does not need today's catalog.
	s.backends.Register(worker.OpenCode, startupTestBackend{})
	if replay, err := s.Start(input); err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("replayed start = %+v, %v", replay, err)
	}
}

type reviewSessionStore struct {
	silenceBackend
	checkout string
}

func (store *reviewSessionStore) DeleteStoredSessions(_ context.Context, d worker.Descriptor, checkout string, ids []string) []string {
	info, err := os.Stat(checkout)
	if err != nil || !info.IsDir() || d.Role != worker.ReadOnly {
		return ids
	}
	store.checkout = checkout
	return nil
}

func TestIndependentReviewRetiresStoredSessionAfterSnapshotCleanup(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	store := &reviewSessionStore{}
	s.backends.Register(worker.OpenCode, store)
	w := Worker{ID: "worker_review", ReviewOf: "request_write", Runtime: RuntimeOpenCode, Role: readOnly, NativeSessionID: "stored"}
	w.Repository = s.reviewDirectory(w.ID)
	removed := s.deleteOwnedSessions(w, nil)
	if len(removed.remaining) != 0 || store.checkout != w.Repository {
		t.Fatalf("stored session cleanup = %+v from %q", removed, store.checkout)
	}
	if _, err := os.Stat(store.checkout); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary cleanup checkout remains: %v", err)
	}
}

func TestIndependentReviewPreservesAnUnownedSnapshotDirectory(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	w := Worker{ID: "worker_review", ReviewOf: "request_write"}
	dir := s.reviewDirectory(w.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.writeReviewSnapshot(t.Context(), w, &reviewSnapshot{}); !errors.Is(err, os.ErrExist) {
		t.Fatalf("snapshot creation overwrote an existing directory: %v", err)
	}
	s.removeReviewSnapshot(w)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("cleanup removed an unowned directory: %v", err)
	}
}

func (b scriptedReviewRuntime) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	select {
	case b.started <- req:
	case <-req.Service.Done():
		return nil, "", req.Service.Err()
	}
	select {
	case reply := <-b.reply:
		return nil, fixtureReview(req.Checkout, reply), nil
	case err := <-b.failure:
		return nil, "", err
	case <-req.Cancel.Done():
		return nil, "", req.Cancel.Err()
	case <-req.Service.Done():
		return nil, "", worker.ErrInterrupted
	}
}

func reviewRuntime() scriptedReviewRuntime {
	return scriptedReviewRuntime{started: make(chan worker.Request, 1), reply: make(chan string, 1), failure: make(chan error, 1)}
}

// waitScriptedTurn waits until the scripted runtime began a turn and returns
// what that turn got.
func waitScriptedTurn(t *testing.T, backend scriptedReviewRuntime) worker.Request {
	t.Helper()
	select {
	case request := <-backend.started:
		return request
	case <-time.After(10 * time.Second):
		fatalWithStacks(t, "timed out waiting for a scripted turn")
	}
	return worker.Request{}
}

// modelCheckoutRecorder records the checkout a reviewer model is validated in.
type modelCheckoutRecorder struct {
	openCodeReviewFixture
	checkout string
	existed  bool
}

func (r *modelCheckoutRecorder) ValidateModel(ctx context.Context, checkout string, stateDirectories []string, settings worker.ModelSettings) error {
	r.checkout = checkout
	_, err := os.Stat(checkout)
	r.existed = err == nil
	return r.scriptedReviewRuntime.ValidateModel(ctx, checkout, stateDirectories, settings)
}

func TestReviewerModelIsValidatedOutsideTheWritersRepository(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	recorder := &modelCheckoutRecorder{openCodeReviewFixture: reviewRuntime().withOpenCodeModelChecks()}
	s.backends.Register(worker.OpenCode, recorder)
	repository := initStartupTestRepository(t)

	options := ReviewerOptions{Runtime: RuntimeOpenCode, Model: "local/test"}
	if err := s.validateReviewModel(t.Context(), options); err != nil {
		t.Fatal(err)
	}

	// The reviewer runs in a fresh folder, so a configuration file of the
	// repository must not make the model look available.
	if recorder.checkout == "" || recorder.checkout == repository {
		t.Fatalf("the model was validated in the writer's repository: %q", recorder.checkout)
	}
	if !recorder.existed {
		t.Errorf("the validation checkout %q did not exist during the call", recorder.checkout)
	}
	if _, err := os.Stat(recorder.checkout); err == nil {
		t.Errorf("the validation checkout %q was not removed", recorder.checkout)
	}
}

func TestIndependentReviewUsesStableSnapshotAndRetainsWriterOwnership(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	writer, reviewer := reviewRuntime(), reviewRuntime()
	s.backends.Register(worker.Codex, writer)
	s.backends.Register(worker.OpenCode, reviewer.withOpenCodeModelChecks())
	input := StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Implement the original task.",
		AskApprovals: true, Reviewer: ReviewerOptions{Runtime: RuntimeOpenCode, Model: "local/test", Effort: "high"},
		WorkerOwner: WorkerOwner{OwnerID: "first", OwnerLabel: "First project"}, SubmissionID: "implement"}
	receipt, err := s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	write := <-writer.started
	save := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(write.Checkout, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		if _, err := gitOutput(t.Context(), write.Checkout, args...); err != nil {
			t.Fatal(err)
		}
	}
	save("tracked", "committed\n")
	git("add", "tracked")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "implementation")
	save("tracked", "staged\n")
	git("add", "tracked")
	save("tracked", "unstaged\n")
	save("new.go", "original source")
	writer.reply <- "implementation done"
	implementation, err := s.Wait(t.Context(), receipt.RequestID)
	if err != nil || implementation.Status != completed || implementation.Review == nil {
		t.Fatalf("implementation = %+v, %v", implementation, err)
	}

	r := implementation.Review
	if r.Status != "pending" || r.WriterRequestID != receipt.RequestID || r.ReviewerRequestID == receipt.RequestID ||
		r.ReviewerWorkerID == receipt.WorkerID || r.Revision != implementation.FinishedRevision || r.Revision.Changes == "" {
		t.Fatalf("review link = %+v", r)
	}
	read := <-reviewer.started
	if read.Checkout == write.Checkout || read.Descriptor.Role != worker.ReadOnly || read.Descriptor.AskApprovals ||
		read.Descriptor.Model != "local/test" || read.Descriptor.Effort != "high" ||
		!strings.Contains(read.Task, input.Task) || !strings.Contains(read.Task, "Reply with only the JSON object, without Markdown or any other text.") ||
		!strings.Contains(read.Task, r.BaseCommit) || !strings.Contains(read.Task, r.Revision.Changes) {
		t.Fatalf("review worker = %+v, task %q", read.Descriptor, read.Task)
	}

	s.mu.Lock()
	writerRun, _ := s.workerLocked(receipt.WorkerID)
	reviewRun, _ := s.workerLocked(r.ReviewerWorkerID)
	// Redelivery of the same completion must neither close done twice nor
	// disturb another active request on the writer.
	s.completeLocked(writerRun, s.requests[receipt.RequestID], "", nil, finishEvidence{snapshot: &reviewSnapshot{}})
	count := len(s.workers)
	s.mu.Unlock()
	if count != 2 {
		t.Fatalf("completion started %d workers", count)
	}
	if replay, err := s.Start(input); err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("replayed start = %+v, %v", replay, err)
	}
	conflict := input
	conflict.Reviewer = ReviewerOptions{}
	if _, err := s.Start(conflict); err == nil {
		t.Fatal("submission replay accepted different reviewer options")
	}
	if _, err := s.Submit(SubmitInput{WorkerID: r.ReviewerWorkerID, Task: "Take over", WorkerOwner: WorkerOwner{OwnerID: "other"}}, Coordinator); err == nil {
		t.Fatal("reviewer accepted another request")
	}

	foreign := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	if _, err := foreign.Status(r.ReviewerRequestID); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("another session read the review: %v", err)
	}
	if _, err := foreign.Cancel(r.ReviewerWorkerID, CancelOptions{}); !errors.Is(err, ErrWorkerNotFound) {
		t.Fatalf("another session canceled the review: %v", err)
	}
	followup, err := s.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Edit during review",
		WorkerOwner: WorkerOwner{OwnerID: "next", OwnerLabel: "Next project"}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	<-writer.started
	save("new.go", "later source")
	writer.reply <- "later change"
	later, err := s.Wait(t.Context(), followup.RequestID)
	if err != nil || later.Review != nil {
		t.Fatalf("follow-up inherited review: %+v, %v", later, err)
	}
	requireSnapshotOwner(t, s, receipt.WorkerID, "next", "Next project")
	requireSnapshotOwner(t, s, r.ReviewerWorkerID, "first", "First project")

	readFile := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(read.Checkout, path))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	var snapshot reviewSnapshot
	if err := json.Unmarshal([]byte(readFile("changes.json")), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Changes.BaseCommit != r.BaseCommit || snapshot.Incomplete != "" || len(snapshot.Untracked) != 1 ||
		snapshot.Untracked[0].Path != "new.go" || readFile(snapshot.Untracked[0].SnapshotFile) != "original source" ||
		!strings.Contains(readFile("committed.patch"), "+committed") || !strings.Contains(readFile("staged.patch"), "+staged") ||
		!strings.Contains(readFile("unstaged.patch"), "+unstaged") {
		t.Fatalf("snapshot = %+v", snapshot)
	}

	reviewer.reply <- withCoverage + `{"verdict":"findings","findings":[{"file":"new.go","line":2,"message":"Missing package declaration"}]}`
	child, err := s.Wait(t.Context(), r.ReviewerRequestID)
	if err != nil || child.Review.Status != "findings" || len(child.Review.Findings) != 1 || child.Review.Findings[0].Line != 2 {
		t.Fatalf("reviewer result = %+v, %v", child, err)
	}
	<-reviewRun.stopped
	if _, err := os.Stat(read.Checkout); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private snapshot remains: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(write.Checkout, "new.go")); err != nil || string(data) != "later source" {
		t.Fatalf("writer checkout after review: %q, %v", data, err)
	}
	result := inspectChanges(t, s, receipt.RequestID, false)
	if result.Review.Status != "findings" || result.Review.Revision != r.Revision || result.Review.Findings[0].File != "new.go" {
		t.Fatalf("writer result = %+v", result.Review)
	}
	bundle, err := s.WaitAnyBundle(t.Context(), "first", "", 0)
	delivered := bundle.Statuses
	if err != nil || len(delivered) != 1 || delivered[0].RequestID != child.RequestID {
		t.Fatalf("reviewer delivery after writer takeover = %+v, %v", delivered, err)
	}
	restored := newStartupTestService(t, s.stateDir, startupTestBackend{})
	status, err := restored.Status(receipt.RequestID)
	if err != nil || status.Review.Status != "findings" || status.Review.ReviewerRequestID != child.RequestID {
		t.Fatalf("restored writer = %+v, %v", status.Review, err)
	}
}

func TestIndependentReviewOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, reply, partial, verdict string
	}{
		{"clean", completed, `{"verdict":"clean","findings":[]}`, "", "clean"},
		{"partial", completed, `{"verdict":"clean"}`, "snapshot incomplete", "incomplete"},
		{"findings in partial capture", completed, `{"verdict":"findings","findings":[{"message":"wrong result"}]}`, "snapshot incomplete", "incomplete"},
		{"forged source", completed, `{"verdict":"findings","findings":[{"message":"wrong result","reviewer_request_id":"other"}]}`, "", "incomplete"},
		{"canceled", canceled, `{"verdict":"clean"}`, "", "incomplete"},
		{"failed", failed, `{"verdict":"clean"}`, "", "incomplete"},
		{"malformed", completed, "looks good", "", "incomplete"},
		{"fenced", completed, "```\n{\"verdict\":\"clean\"}\n```", "", "clean"},
		{"fenced with tag and whitespace", completed, "  \n```json\n{\"verdict\":\"findings\",\"findings\":[{\"message\":\"broken\"}]}\n```\n ", "", "findings"},
		{"preamble", completed, "Here is my verdict:\n{\"verdict\":\"clean\"}", "", "incomplete"},
		{"preamble before fence", completed, "Verdict:\n```json\n{\"verdict\":\"clean\"}\n```", "", "incomplete"},
		{"two fenced objects", completed, "```json\n{\"verdict\":\"clean\"}\n{\"verdict\":\"clean\"}\n```", "", "incomplete"},
		{"fenced unknown field", completed, "```json\n{\"verdict\":\"clean\",\"extra\":1}\n```", "", "incomplete"},
		{"fenced broken json", completed, "```json\n{\"verdict\":\n```", "", "incomplete"},
		{"unclosed fence", completed, "```json\n{\"verdict\":\"clean\"}", "", "incomplete"},
		{"trailing", completed, `{"verdict":"clean"} {}`, "", "incomplete"},
		{"contradictory", completed, `{"verdict":"clean","findings":[{"message":"broken"}]}`, "", "incomplete"},
		{"misspelled findings", completed, `{"verdict":"clean","findngs":[{"message":"broken"}]}`, "", "incomplete"},
		{"missing finding", completed, `{"verdict":"findings"}`, "", "incomplete"},
		{"location without path", completed, `{"verdict":"findings","findings":[{"line":2,"message":"broken"}]}`, "", "incomplete"},
		{"refused steps behind the verdict", completed, "{\"verdict\":\"clean\"}\n\nBetter Orchestrator refused the command `ls`: not allowed.\nBetter Orchestrator refused the command `cat a\n\nb`: not allowed.", "", "clean"},
		{"refused steps behind a fence", completed, "```json\n{\"verdict\":\"clean\"}\n```\n\nBetter Orchestrator refused the command `ls`: not allowed.", "", "clean"},
		{"only refused steps", completed, "Better Orchestrator refused the command `ls`: not allowed.", "", "incomplete"},
		{"reviewer incomplete", completed, `{"verdict":"incomplete","reason":"Missing test fixture"}`, "", "incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := Request{Status: tc.status, Reply: tc.reply, Review: &Review{CaptureError: tc.partial}}
			result := reviewOutcome(request, t.Context())
			if result.Status != tc.verdict || result.Status == "incomplete" && result.Reason == "" && result.CaptureError == "" {
				t.Fatalf("verdict = %+v", result)
			}
		})
	}
}

func TestIndependentReviewOptions(t *testing.T) {
	t.Parallel()
	s := capabilityService(t, nil)
	for _, tc := range []struct {
		role    string
		options ReviewerOptions
	}{
		{readOnly, ReviewerOptions{Runtime: RuntimeCodex}},
		{writing, ReviewerOptions{Model: "model-without-runtime"}},
		{writing, ReviewerOptions{Runtime: "unknown"}},
		{writing, ReviewerOptions{Runtime: RuntimeClaudeCode, Model: "unsupported"}},
		{writing, ReviewerOptions{Runtime: RuntimeCodex, Effort: "unsupported"}},
		{writing, ReviewerOptions{Runtime: RuntimeOpenCode, Model: "missing-provider"}},
	} {
		if _, err := s.resolveWorkerStart(askedStart{Role: tc.role, Reviewer: tc.options}); err == nil {
			t.Errorf("admitted reviewer %+v on %s", tc.options, tc.role)
		}
	}
}

func TestIndependentReviewSkipsUnchangedFailedAndCanceledWrites(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	writer, reviewer := reviewRuntime(), reviewRuntime()
	s.backends.Register(worker.Codex, writer)
	s.backends.Register(worker.ClaudeCode, reviewer)
	options := ReviewerOptions{Runtime: RuntimeClaudeCode}
	receipt, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Inspect", Reviewer: options})
	if err != nil {
		t.Fatal(err)
	}

	for _, status := range []string{completed, failed, canceled} {
		if status != completed {
			receipt, err = s.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Try a change", Reviewer: options}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := <-writer.started
		switch status {
		case completed:
			writer.reply <- "unchanged"
		case failed:
			if err := os.WriteFile(filepath.Join(req.Checkout, "partial"), []byte("failed"), 0600); err != nil {
				t.Fatal(err)
			}
			writer.failure <- errors.New("writer failed")
		case canceled:
			if err := os.WriteFile(filepath.Join(req.Checkout, "partial"), []byte("canceled"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
				t.Fatal(err)
			}
		}

		result, err := s.Wait(t.Context(), receipt.RequestID)
		if err != nil || result.Status != status || result.Review != nil {
			t.Fatalf("writer %s = %+v, %v", status, result, err)
		}
	}

	receipt, err = s.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Add a file with an unsupported encoding", Reviewer: options}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	req := <-writer.started
	if err := os.WriteFile(filepath.Join(req.Checkout, "source.txt"), []byte("caf\xe9"), 0600); err != nil {
		t.Fatal(err)
	}
	writer.reply <- "added source"
	result, err := s.Wait(t.Context(), receipt.RequestID)
	if err != nil || result.Review == nil {
		t.Fatalf("changed follow-up = %+v, %v", result, err)
	}
	<-reviewer.started
	reviewer.reply <- actionableVerdict
	child, err := s.Wait(t.Context(), result.Review.ReviewerRequestID)
	if err != nil || child.Review.Status != "incomplete" || !strings.Contains(child.Review.CaptureError, "file cannot be represented as source text") ||
		!strings.Contains(child.Reply, "Independent review · incomplete") || !strings.Contains(child.Reply, "Return 42.") {
		t.Fatalf("findings on a partial snapshot: %+v, %v", child, err)
	}
}

func TestIndependentReviewTimeoutAndFailedStart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend worker.Backend
		reason  string
	}{
		{"timeout", reviewRuntime(), "timed out"},
		{"startup failure", startupTestBackend{err: errors.New("review runtime missing")}, "review runtime missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
			writer := reviewRuntime()
			s.backends.Register(worker.Codex, writer)
			s.backends.Register(worker.OpenCode, tc.backend)
			if tc.name == "timeout" {
				s.reviewTimeout = 500 * time.Millisecond
			}
			receipt, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Write source", Reviewer: ReviewerOptions{Runtime: RuntimeOpenCode}})
			if err != nil {
				t.Fatal(err)
			}
			req := <-writer.started
			if err := os.WriteFile(filepath.Join(req.Checkout, "source"), []byte("code"), 0600); err != nil {
				t.Fatal(err)
			}
			writer.reply <- "done"
			implementation, err := s.Wait(t.Context(), receipt.RequestID)
			if err != nil || implementation.Review == nil {
				t.Fatalf("implementation = %+v, %v", implementation, err)
			}
			child, err := s.Wait(t.Context(), implementation.Review.ReviewerRequestID)
			if err != nil || child.Review.Status != "incomplete" || !strings.Contains(child.Review.Reason, tc.reason) {
				t.Fatalf("review = %+v, %v", child.Review, err)
			}
			parent, err := s.Status(receipt.RequestID)
			if err != nil || parent.Review.Status != "incomplete" || parent.Review.Reason != child.Review.Reason {
				t.Fatalf("writer review = %+v, %v", parent.Review, err)
			}
		})
	}
}

func TestIndependentReviewRecoveryRetiresInterruptedSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writerTree := t.TempDir()
	link := &Review{WriterRequestID: "request_write", ReviewerRequestID: "request_review", ReviewerWorkerID: "worker_review",
		Status: "pending", Revision: RequestRevision{Head: "reviewed"}}
	writer := Worker{ID: "worker_write", Role: writing, Worktree: &Worktree{Path: writerTree}}
	parent := Request{Receipt: Receipt{RequestID: link.WriterRequestID, WorkerID: writer.ID}, Status: completed, Review: link}
	reviewer := Worker{ID: link.ReviewerWorkerID, Role: readOnly, ReviewOf: parent.RequestID, Repository: writerTree}
	child := Request{Receipt: Receipt{RequestID: link.ReviewerRequestID, WorkerID: reviewer.ID}, Status: working, Review: link}
	writeArchiveFixture(t, filepath.Join(dir, parent.RequestID+".json"), historyRecord{Worker: writer, Request: parent})
	writeArchiveFixture(t, filepath.Join(dir, child.RequestID+".json"), historyRecord{Worker: reviewer, Request: child})
	snapshot := filepath.Join(dir, ".review-"+reviewer.ID)
	if err := os.Mkdir(snapshot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapshot, ".owned-by-"+reviewer.ID), nil, 0600); err != nil {
		t.Fatal(err)
	}

	s := newStartupTestService(t, dir, startupTestBackend{})
	status, err := s.Status(parent.RequestID)
	if err != nil || status.Review.Status != "incomplete" || len(status.Review.Reviewers) != 1 || status.Review.Reviewers[0].Focus != "general" || !strings.Contains(status.Review.Reason, interrupted) {
		t.Fatalf("recovered review = %+v, %v", status.Review, err)
	}
	if _, err := os.Stat(snapshot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted snapshot remains: %v", err)
	}
	if _, err := os.Stat(writerTree); err != nil {
		t.Fatalf("recovery touched the writer's worktree: %v", err)
	}
	if len(s.List().Workers) != 1 || len(s.requests) != 2 {
		t.Fatal("restart reopened or duplicated the reviewer")
	}
	closed := s.ListClosedWorkers("", true, "").Workers
	if len(closed) != 1 || closed[0].ID != reviewer.ID || closed[0].ClosedAt.IsZero() {
		t.Fatalf("closed list = %+v, want the recovered reviewer with a close time", closed)
	}
	again := restartService(t, dir).ListClosedWorkers("", true, "").Workers
	if len(again) != 1 || !again[0].ClosedAt.Equal(closed[0].ClosedAt) {
		t.Fatalf("closed list after another restart = %+v, want the original close time %s", again, closed[0].ClosedAt)
	}
}
