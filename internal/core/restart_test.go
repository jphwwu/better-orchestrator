package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// modelBackend opens one session per model and fails every request on a model
// the provider rejects, like an account without credit for that provider.
type modelBackend struct {
	mu     sync.Mutex
	opened []string
	ran    []string
}

type modelSession struct {
	model string
	ctx   context.Context
}

func (s *modelSession) Close()                         {}
func (s *modelSession) Reusable() bool                 { return true }
func (s *modelSession) StopBackgroundTerminals() error { return nil }
func (s *modelSession) WaitForWork(wake <-chan struct{}) bool {
	select {
	case <-wake:
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (*modelBackend) PreparesAtStart() bool { return true }

func (b *modelBackend) Open(ctx, _ context.Context, d worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.opened = append(b.opened, d.Model)
	return &modelSession{model: d.Model, ctx: ctx}, worker.OpenInfo{Provider: "fixture", Model: d.Model}, nil
}

func (b *modelBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if session == nil {
		opened, _, err := b.Open(req.Service, req.Service, req.Descriptor, req.Checkout, req.History)
		if err != nil {
			return nil, "", err
		}
		session = opened
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	model := session.(*modelSession).model
	b.ran = append(b.ran, model+": "+req.Task)
	if strings.HasPrefix(model, "broke/") {
		return session, "", errors.New("OpenCode session/prompt failed (ACP code -32603): Insufficient balance")
	}

	return session, "done on " + model, nil
}

type reopeningModelBackend struct {
	*modelBackend
	worker.StartModelValidator
	worker.ModelChangeSupport
}

func newModelService(t *testing.T) (*Service, *modelBackend) {
	t.Helper()
	backend := &modelBackend{}
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.backends.Register(worker.OpenCode, reopeningModelBackend{backend, opencode.Backend{}, opencode.Backend{}})
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})

	return service, backend
}

func startFailingWorker(t *testing.T, service *Service) Receipt {
	t.Helper()
	receipt, err := service.Start(StartInput{
		Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing,
		Model: "broke/glm-5.3", Task: "Implement ticket 02.",
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil || result.Status != failed || !strings.Contains(result.Error, "Insufficient balance") {
		t.Fatalf("first request = %+v, %v", result, err)
	}

	return receipt
}

func TestStatusOffersARetryForAFailedRequestOnly(t *testing.T) {
	t.Parallel()
	service, _ := newModelService(t)
	receipt := startFailingWorker(t, service)

	status, err := service.Status(receipt.RequestID)
	if err != nil || !status.CanRetry || !strings.Contains(status.Error, "Insufficient balance") {
		t.Fatalf("failed request status = %+v, %v", status, err)
	}

	healthy, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Say hello."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	// The failed request is no longer the worker's latest, so it is not retryable.
	if status, err = service.Status(receipt.RequestID); err != nil || status.CanRetry {
		t.Fatalf("superseded failure status = %+v, %v", status, err)
	}
	if _, err := service.Wait(t.Context(), healthy.RequestID); err != nil {
		t.Fatal(err)
	}
}

func TestRetryRunsTheFailedTaskAgainInTheSameWorker(t *testing.T) {
	t.Parallel()
	service, backend := newModelService(t)
	receipt := startFailingWorker(t, service)

	retry, err := service.RetryFailedRequest(receipt.WorkerID)
	if err != nil || retry.WorkerID != receipt.WorkerID || retry.RequestID == receipt.RequestID {
		t.Fatalf("retry = %+v, %v", retry, err)
	}

	result, err := service.Wait(t.Context(), retry.RequestID)
	if err != nil || result.Status != failed || result.Task != "Implement ticket 02." || result.Sender != User {
		t.Fatalf("retried request = %+v, %v", result, err)
	}
	if got := len(backend.ran); got != 2 {
		t.Fatalf("backend ran %d requests: %v", got, backend.ran)
	}
}

func TestRetryNeedsAFailedLatestRequest(t *testing.T) {
	t.Parallel()
	service, _ := newModelService(t)
	receipt := startFailingWorker(t, service)
	retry, err := service.RestartWithModel(t.Context(), receipt.WorkerID, codex.ModelSettings{Model: "fixture/good"})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := service.Wait(t.Context(), retry.RequestID); err != nil || result.Status != completed {
		t.Fatalf("restarted request = %+v, %v", result, err)
	}

	if _, err := service.RetryFailedRequest(receipt.WorkerID); !errors.Is(err, errNoFailedRequest) {
		t.Fatalf("retry after success: %v", err)
	}
	if _, err := service.RetryFailedRequest("worker_unknown"); !errors.Is(err, ErrWorkerNotFound) {
		t.Fatalf("retry of an unknown worker: %v", err)
	}
}

func TestRestartWithModelReopensTheSessionOnTheNewModelInTheSameWorktree(t *testing.T) {
	t.Parallel()
	service, backend := newModelService(t)
	receipt := startFailingWorker(t, service)
	before := service.List().Workers[0]

	restart, err := service.RestartWithModel(t.Context(), receipt.WorkerID, codex.ModelSettings{Model: "fixture/good"})
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.Wait(t.Context(), restart.RequestID)
	if err != nil || result.Status != completed || result.Reply != "done on fixture/good" || result.Task != "Implement ticket 02." {
		t.Fatalf("restarted request = %+v, %v", result, err)
	}

	after := service.List().Workers[0]
	if after.Model != "fixture/good" || after.ID != before.ID || after.Worktree == nil || after.Worktree.Path != before.Worktree.Path {
		t.Fatalf("worker changed from %+v to %+v", before, after)
	}
	if got := strings.Join(backend.opened, ","); got != "broke/glm-5.3,fixture/good" {
		t.Fatalf("sessions opened for %s", got)
	}

	// Later requests stay on the new model without reopening again.
	next, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Continue."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := service.Wait(t.Context(), next.RequestID); err != nil || result.Reply != "done on fixture/good" {
		t.Fatalf("follow-up = %+v, %v", result, err)
	}
	if len(backend.opened) != 2 {
		t.Fatalf("sessions opened: %v", backend.opened)
	}
}

func TestRestartWithAnInvalidOpenCodeModelKeepsTheWorkerAsItWas(t *testing.T) {
	t.Parallel()
	service, _ := newModelService(t)
	receipt := startFailingWorker(t, service)

	for _, model := range []string{"", "no-provider", "bad model/x"} {
		if _, err := service.RestartWithModel(t.Context(), receipt.WorkerID, codex.ModelSettings{Model: model}); err == nil {
			t.Fatalf("model %q was accepted", model)
		}
	}

	if got := service.List().Workers[0].Model; got != "broke/glm-5.3" {
		t.Fatalf("worker model = %q", got)
	}
	if status, err := service.Status(receipt.RequestID); err != nil || !status.CanRetry {
		t.Fatalf("status after rejected restarts = %+v, %v", status, err)
	}
}

func TestRestartIsUnavailableForClaudeCodeWorkers(t *testing.T) {
	t.Parallel()
	service, _ := newModelService(t)
	receipt := startFailingWorker(t, service)
	service.mu.Lock()
	service.workers[0].worker.Runtime = RuntimeClaudeCode
	service.mu.Unlock()

	if _, err := service.RestartWithModel(t.Context(), receipt.WorkerID, codex.ModelSettings{Model: "a/b"}); err == nil ||
		!strings.Contains(err.Error(), "cannot be changed") {
		t.Fatalf("restart error = %v", err)
	}
}
