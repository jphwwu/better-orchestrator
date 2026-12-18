package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// rejectingBackend opens sessions that confirm a model and effort, and
// answers prompts from rejectFrom on with a provider's refusal of the model.
// Earlier prompts succeed. dirty, when set, runs in the checkout first, like
// a worker that wrote files before the provider refused.
type rejectingBackend struct {
	mu         sync.Mutex
	prompts    int
	rejectFrom int
	dirty      func(checkout string)
	// hold, when set, makes the first prompt wait for it to be closed after it
	// reported itself on entered.
	hold    chan struct{}
	entered chan struct{}
	// endErr, when set, is what the session's EndWorkerProcesses returns.
	endErr error
	// work, when set, runs in the checkout on every prompt that succeeds, like
	// a worker that changed files.
	work func(checkout string)
	// refuse, when set, makes every prompt end with a refusal by the model
	// after some text.
	refuse bool
}

func (*rejectingBackend) PreparesAtStart() bool { return true }

func (b *rejectingBackend) Open(service, _ context.Context, _ worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	return &rejectingSession{service: service, endErr: b.endErr}, worker.OpenInfo{
		Provider: "github-copilot", Model: "gpt-5.6-luna",
		VerifiedModel: "github-copilot/gpt-5.6-luna", EffectiveEffort: "medium",
	}, nil
}

func (b *rejectingBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	b.mu.Lock()
	b.prompts++
	first := b.prompts == 1
	rejected := b.prompts >= b.rejectFrom
	b.mu.Unlock()

	if b.refuse {
		return session, "I started, but", &worker.ModelRefusedError{Model: "github-copilot/gpt-5.6-luna"}
	}

	if first && b.hold != nil {
		close(b.entered)
		<-b.hold
	}

	if !rejected {
		if b.work != nil {
			b.work(req.Checkout)
		}
		return session, "done", nil
	}
	if b.dirty != nil {
		b.dirty(req.Checkout)
	}

	return session, "", &worker.ModelRejectedError{
		Model: "github-copilot/gpt-5.6-luna",
		Err:   errors.New("OpenCode session/prompt failed (ACP code -32603). Provider message: The requested model is not supported"),
	}
}

type rejectingSession struct {
	service context.Context
	endErr  error
}

func (s *rejectingSession) EndWorkerProcesses() error { return s.endErr }

func (*rejectingSession) Close()                         {}
func (*rejectingSession) Reusable() bool                 { return true }
func (*rejectingSession) StopBackgroundTerminals() error { return nil }
func (s *rejectingSession) WaitForWork(wake <-chan struct{}) bool {
	select {
	case <-wake:
		return true
	case <-s.service.Done():
		return false
	}
}

func newRejectingService(t *testing.T, backend *rejectingBackend) *Service {
	t.Helper()
	service, _ := newRejectingServiceIn(t, t.TempDir(), backend)
	return service
}

// newRejectingServiceIn starts a service on stateDir and returns it with the
// function that shuts it down, for a test that restarts it.
func newRejectingServiceIn(t *testing.T, stateDir string, backend *rejectingBackend) (*Service, func()) {
	t.Helper()
	restore := replaceBackends(t, stateDir, func(*Service, func(*Service) *worker.Registry) *worker.Registry {
		registry := worker.NewRegistry()
		registry.Register(worker.OpenCode, backend)
		return registry
	})
	defer restore()

	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	shutdown := func() {
		cancel()
		service.WaitForShutdown()
	}
	t.Cleanup(shutdown)

	return service, shutdown
}

func startRejectedWriter(t *testing.T, service *Service) (Receipt, Request) {
	t.Helper()
	receipt, err := service.Start(StartInput{
		Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing,
		Model: "github-copilot/gpt-5.6-luna", Task: "Implement the change",
	})
	if err != nil {
		t.Fatal(err)
	}

	outcome, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}

	return receipt, outcome
}

func onlyWorker(t *testing.T, service *Service) Worker {
	t.Helper()
	workers := service.List().Workers
	if len(workers) != 1 {
		t.Fatalf("workers = %+v, want one", workers)
	}

	return workers[0]
}

func TestOpenCodeWorkerReportsWhatTheSessionConfirmed(t *testing.T) {
	t.Parallel()
	service := newRejectingService(t, &rejectingBackend{rejectFrom: 99})
	_, outcome := startRejectedWriter(t, service)
	if outcome.Status != completed {
		t.Fatalf("outcome = %+v", outcome)
	}

	usage := onlyWorker(t, service).Usage
	if usage == nil || usage.VerifiedModel != "github-copilot/gpt-5.6-luna" || usage.EffectiveEffort != "medium" ||
		usage.RequestedModel != "github-copilot/gpt-5.6-luna" {
		t.Fatalf("usage = %+v, want the model and effort the session confirmed", usage)
	}

	status, err := service.Status(outcome.RequestID)
	if err != nil || status.Usage == nil || status.Usage.VerifiedModel != "github-copilot/gpt-5.6-luna" || status.Usage.EffectiveEffort != "medium" {
		t.Fatalf("request status usage = %+v, %v", status.Usage, err)
	}
}

func TestRejectedModelAtTheFirstPromptFailsTheWorkerAndRemovesAnUnchangedWorktree(t *testing.T) {
	t.Parallel()
	service := newRejectingService(t, &rejectingBackend{rejectFrom: 1})
	receipt, outcome := startRejectedWriter(t, service)

	for _, want := range []string{
		"the provider rejected model github-copilot/gpt-5.6-luna", "The requested model is not supported",
		"The worktree had no changes and was removed.",
	} {
		if outcome.Status != failed || !strings.Contains(outcome.Error, want) {
			t.Fatalf("outcome = %+v, want a failure that says %q", outcome, want)
		}
	}

	failedWorker := onlyWorker(t, service)
	if failedWorker.ID != receipt.WorkerID || failedWorker.Closed || failedWorker.Status != ready || !failedWorker.WorktreeRemoved {
		t.Fatalf("worker = %+v, want it listed as ready with its failed request and no worktree", failedWorker)
	}
	if _, err := os.Lstat(failedWorker.Worktree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worktree remains: %v", err)
	}
	if branches, err := gitOutput(t.Context(), failedWorker.Repository, "branch", "--list", failedWorker.Worktree.Branch); err != nil || branches != "" {
		t.Fatalf("the start branch remains: %q, %v", branches, err)
	}
	if status, err := service.Status(receipt.RequestID); err != nil || status.CanRetry || status.Status != failed || !status.WorktreeRemoved {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestRejectedModelKeepsAWorktreeThatHoldsTheWorkersFiles(t *testing.T) {
	t.Parallel()
	service := newRejectingService(t, &rejectingBackend{rejectFrom: 1, dirty: func(checkout string) {
		if err := os.WriteFile(filepath.Join(checkout, "notes.txt"), []byte("work in progress"), 0600); err != nil {
			t.Error(err)
		}
	}})
	_, outcome := startRejectedWriter(t, service)

	if outcome.Status != failed || !strings.Contains(outcome.Error, "the provider rejected model") ||
		!strings.Contains(outcome.Error, "The worktree was kept: Checkout has uncommitted files") {
		t.Fatalf("outcome = %+v", outcome)
	}

	kept := onlyWorker(t, service)
	if kept.WorktreeRemoved {
		t.Fatalf("worker = %+v, want its worktree kept", kept)
	}
	if _, err := os.Stat(filepath.Join(kept.Worktree.Path, "notes.txt")); err != nil {
		t.Fatalf("the worker's file is gone: %v", err)
	}
}

func TestRejectedModelAfterEarlierWorkKeepsTheWorktree(t *testing.T) {
	t.Parallel()
	service := newRejectingService(t, &rejectingBackend{rejectFrom: 2})
	receipt, first := startRejectedWriter(t, service)
	if first.Status != completed {
		t.Fatalf("first request = %+v", first)
	}

	followUp, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Continue"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := service.Wait(t.Context(), followUp.RequestID)
	if err != nil {
		t.Fatal(err)
	}

	if outcome.Status != failed || !strings.Contains(outcome.Error, "the provider rejected model") ||
		strings.Contains(outcome.Error, "worktree") {
		t.Fatalf("follow-up = %+v, want the rejection without a worktree note", outcome)
	}
	if kept := onlyWorker(t, service); kept.WorktreeRemoved {
		t.Fatalf("worker = %+v, want its worktree kept after earlier work", kept)
	}
}

func TestRejectedModelKeepsTheWorktreeWhenTheWorkersProcessesDidNotEnd(t *testing.T) {
	t.Parallel()
	service := newRejectingService(t, &rejectingBackend{rejectFrom: 1, endErr: errors.New("a worker process survived")})
	_, outcome := startRejectedWriter(t, service)

	for _, want := range []string{
		"the provider rejected model github-copilot/gpt-5.6-luna", "a worker process survived",
		"The worktree was kept: a process of the worker may still be running",
	} {
		if outcome.Status != failed || !strings.Contains(outcome.Error, want) {
			t.Fatalf("outcome = %+v, want a failure that says %q", outcome, want)
		}
	}
	if strings.Contains(outcome.Error, "was removed") {
		t.Fatalf("outcome = %+v, want the worktree kept", outcome)
	}

	kept := onlyWorker(t, service)
	if kept.WorktreeRemoved {
		t.Fatalf("worker = %+v, want its worktree kept", kept)
	}
	if _, err := os.Stat(kept.Worktree.Path); err != nil {
		t.Fatalf("the worktree is gone: %v", err)
	}
}

func TestRejectedModelRemovesARestoredWorktreeButKeepsItsBranch(t *testing.T) {
	t.Parallel()
	var service *Service
	service = newRejectingService(t, &rejectingBackend{rejectFrom: 1, dirty: func(string) {
		service.mu.Lock()
		defer service.mu.Unlock()

		for _, run := range service.workers {
			run.worker.Worktree.Restored = true
		}
	}})
	_, outcome := startRejectedWriter(t, service)

	if outcome.Status != failed || !strings.Contains(outcome.Error, "The worktree had no changes and was removed.") {
		t.Fatalf("outcome = %+v", outcome)
	}

	removed := onlyWorker(t, service)
	if !removed.WorktreeRemoved {
		t.Fatalf("worker = %+v, want its worktree removed", removed)
	}
	if branches, err := gitOutput(t.Context(), removed.Repository, "branch", "--list", removed.Worktree.Branch); err != nil || branches == "" {
		t.Fatalf("the branch of a restored worktree was deleted: %q, %v", branches, err)
	}
}

func TestRejectedModelKeepsTheWorktreeWhileAnotherRequestIsQueued(t *testing.T) {
	t.Parallel()
	backend := &rejectingBackend{rejectFrom: 1, hold: make(chan struct{}), entered: make(chan struct{})}
	service := newRejectingService(t, backend)
	receipt, err := service.Start(StartInput{
		Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing,
		Model: "github-copilot/gpt-5.6-luna", Task: "Implement the change",
	})
	if err != nil {
		t.Fatal(err)
	}

	// The second request is queued while the first one is still running.
	<-backend.entered
	queued, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Continue"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	close(backend.hold)

	first, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != failed || !strings.Contains(first.Error, "the provider rejected model") ||
		!strings.Contains(first.Error, "The worktree was kept: The worker has active or queued work") ||
		strings.Contains(first.Error, "was removed") {
		t.Fatalf("first request = %+v, want the rejection and why the worktree stays", first)
	}

	second, err := service.Wait(t.Context(), queued.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != failed || !strings.Contains(second.Error, "the provider rejected model") ||
		strings.Contains(second.Error, "verify") {
		t.Fatalf("queued request = %+v, want the provider's rejection", second)
	}

	kept := onlyWorker(t, service)
	if kept.WorktreeRemoved {
		t.Fatalf("worker = %+v, want its worktree kept", kept)
	}
	if _, err := os.Stat(kept.Worktree.Path); err != nil {
		t.Fatalf("the worktree is gone: %v", err)
	}
}
