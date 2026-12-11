package core

import (
	"context"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// costBackend is a read-only runtime whose requests report the usage a test
// scripts for them, through the same callback a real backend uses. A script
// returns the reply and error of the request; it may keep the callback to
// report after the request ended.
type costBackend struct {
	mu      sync.Mutex
	prompts int
	script  func(prompt int, req worker.Request) (string, error)
}

func (*costBackend) PreparesAtStart() bool { return true }

func (b *costBackend) Open(service, _ context.Context, _ worker.Descriptor, _, _ string) (worker.Session, worker.OpenInfo, error) {
	return &rejectingSession{service: service}, worker.OpenInfo{Provider: "anthropic", Model: "fixture"}, nil
}

func (b *costBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	b.mu.Lock()
	b.prompts++
	prompt := b.prompts
	b.mu.Unlock()

	reply, err := b.script(prompt, req)
	return session, reply, err
}

func newCostService(t *testing.T, stateDir string, backend *costBackend) (*Service, func()) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	previous := newBackends
	newBackends = func(*Service) *worker.Registry {
		registry := worker.NewRegistry()
		registry.Register(worker.ClaudeCode, backend)
		return registry
	}
	defer func() { newBackends = previous }()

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

func startCostWorker(t *testing.T, service *Service) Receipt {
	t.Helper()
	receipt, err := service.Start(StartInput{
		Repository: initStartupTestRepository(t), Runtime: RuntimeClaudeCode, Task: "First request",
	})
	if err != nil {
		t.Fatal(err)
	}

	return receipt
}

func submitAndWait(t *testing.T, service *Service, workerID, task string) Request {
	t.Helper()
	receipt, err := service.Submit(SubmitInput{WorkerID: workerID, Task: task}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}

	return outcome
}

func tokens(input, output, cached int64) worker.TokenCounts {
	return worker.TokenCounts{
		TotalTokens: input + output, InputTokens: input, CachedInputTokens: cached, OutputTokens: output,
	}
}

func TestTwoRequestsOfOneWorkerShowTheirOwnTokens(t *testing.T) {
	backend := &costBackend{script: func(prompt int, req worker.Request) (string, error) {
		req.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(int64(prompt)*1000, int64(prompt)*10, 0), HasTokens: true, Final: true})
		return "done", nil
	}}
	service, _ := newCostService(t, t.TempDir(), backend)
	first := startCostWorker(t, service)
	if _, err := service.Wait(t.Context(), first.RequestID); err != nil {
		t.Fatal(err)
	}
	second := submitAndWait(t, service, first.WorkerID, "Second request")

	firstStatus, err := service.Status(first.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if cost := firstStatus.Cost; cost == nil || cost.State != CostMeasured || cost.Tokens == nil || cost.Tokens.InputTokens != 1000 || cost.Tokens.OutputTokens != 10 {
		t.Fatalf("first request cost = %+v, want measured 1000 in / 10 out", cost)
	}
	if cost := second.Cost; cost == nil || cost.State != CostMeasured || cost.Tokens == nil || cost.Tokens.InputTokens != 2000 || cost.Tokens.OutputTokens != 20 {
		t.Fatalf("second request cost = %+v, want measured 2000 in / 20 out, not the worker's total", cost)
	}
}
