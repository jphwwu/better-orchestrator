package core

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// recordingBackend spends its session after each request, so every follow-up
// reopens one, and records what each request carried.
type recordingBackend struct {
	startupTestBackend
	mu       sync.Mutex
	models   []string
	efforts  []string
	requests []worker.ModelSettings
}

func (b *recordingBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, nil
}

func (b *recordingBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.models = append(b.models, req.Descriptor.Model)
	b.efforts = append(b.efforts, req.Descriptor.Effort)
	b.requests = append(b.requests, req.Requested)
	return nil, "done", nil
}

func startOpenCodeWorkerWithModel(t *testing.T) (*Service, *recordingBackend, Receipt) {
	t.Helper()

	backend := &recordingBackend{}
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.backends.Register(worker.OpenCode, backend)
	effort := "high"
	receipt, err := service.Start(StartInput{
		Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "First",
		Model: "opencode-go/minimax-m4", Effort: &effort,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	return service, backend, receipt
}

func TestFollowUpToAnOpenCodeWorkerAcceptsItsOwnModelAndEffort(t *testing.T) {
	t.Parallel()
	service, backend, first := startOpenCodeWorkerWithModel(t)
	model, effort := "opencode-go/minimax-m4", "high"

	for _, input := range []SubmitInput{
		{WorkerID: first.WorkerID, Task: "Own model", Model: &model},
		{WorkerID: first.WorkerID, Task: "Own effort", Effort: &effort},
		{WorkerID: first.WorkerID, Task: "Both", Model: &model, Effort: &effort},
	} {
		receipt, err := service.Submit(input, Coordinator)
		if err != nil {
			t.Fatalf("%s: %v", input.Task, err)
		}
		if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
			t.Fatal(err)
		}
	}

	backend.mu.Lock()
	defer backend.mu.Unlock()

	for index, requested := range backend.requests {
		if requested != (worker.ModelSettings{}) {
			t.Errorf("request %d asked the runtime to change its settings: %+v", index, requested)
		}
		if backend.models[index] != model || backend.efforts[index] != effort {
			t.Errorf("request %d ran on %q %q, want the worker's %q %q", index, backend.models[index], backend.efforts[index], model, effort)
		}
	}
}

func TestFollowUpToAnOpenCodeWorkerRejectsAnotherModelOrEffort(t *testing.T) {
	t.Parallel()
	service, _, first := startOpenCodeWorkerWithModel(t)
	other, otherEffort := "opencode-go/glm-5.3", "low"
	model := "opencode-go/minimax-m4"

	for name, input := range map[string]SubmitInput{
		"another model":  {WorkerID: first.WorkerID, Task: "Other", Model: &other},
		"another effort": {WorkerID: first.WorkerID, Task: "Other", Effort: &otherEffort},
		"own model, another effort": {
			WorkerID: first.WorkerID, Task: "Other", Model: &model, Effort: &otherEffort,
		},
	} {
		_, err := service.Submit(input, Coordinator)
		if err == nil || !strings.Contains(err.Error(), "model changes on follow-up requests are unavailable for OpenCode") {
			t.Errorf("%s: err = %v", name, err)
		}
	}

	snapshot := service.Snapshot()
	if got := len(snapshot.Requests); got != 1 {
		t.Errorf("a rejected follow-up left %d requests, want 1", got)
	}
	if !slices.ContainsFunc(snapshot.Workers, func(w Worker) bool { return w.ID == first.WorkerID }) {
		t.Error("the worker disappeared")
	}
}
