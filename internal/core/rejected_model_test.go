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
}

func (*rejectingBackend) PreparesAtStart() bool { return true }

func (*rejectingBackend) Open(service, _ context.Context, _ worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	return &rejectingSession{service: service}, worker.OpenInfo{
		Provider: "github-copilot", Model: "gpt-5.6-luna",
		VerifiedModel: "github-copilot/gpt-5.6-luna", EffectiveEffort: "medium",
	}, nil
}

func (b *rejectingBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	b.mu.Lock()
	b.prompts++
	rejected := b.prompts >= b.rejectFrom
	b.mu.Unlock()

	if !rejected {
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

type rejectingSession struct{ service context.Context }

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
	previous := newBackends
	newBackends = func(*Service) *worker.Registry {
		registry := worker.NewRegistry()
		registry.Register(worker.OpenCode, backend)
		return registry
	}
	defer func() { newBackends = previous }()

	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})

	return service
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
