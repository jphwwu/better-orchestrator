package core

import (
	"context"
	"errors"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type shutdownSession struct{ reusable bool }

func (s shutdownSession) Close()                           {}
func (s shutdownSession) Reusable() bool                   { return s.reusable }
func (s shutdownSession) WaitForWork(<-chan struct{}) bool { return false }
func (s shutdownSession) StopBackgroundTerminals() error   { return nil }

// shutdownBackend runs one scripted request. Run announces itself on entered,
// waits for the service to stop, and then answers like a backend that
// observed the shutdown at that moment.
type shutdownBackend struct {
	entered chan struct{}
	outcome func(req worker.Request) (worker.Session, string, error)
}

func (b *shutdownBackend) PreparesAtStart() bool { return false }

func (b *shutdownBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b *shutdownBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	close(b.entered)
	<-req.Service.Done()
	return b.outcome(req)
}

// runUntilShutdown starts a worker, lets its request reach the backend, stops
// the service, and returns the request as a restarted service recovers it.
func runUntilShutdown(t *testing.T, runtime Runtime, outcome func(req worker.Request) (worker.Session, string, error)) RequestStatus {
	t.Helper()
	backend := &shutdownBackend{entered: make(chan struct{}), outcome: outcome}
	stateDir := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	service.backends.Register(worker.Runtime(runtime), backend)

	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: runtime, Task: "Work until the service stops."})
	if err != nil {
		t.Fatal(err)
	}
	<-backend.entered

	stop()
	service.WaitForShutdown()

	restartedContext, stopRestarted := context.WithCancel(t.Context())
	restarted, err := NewService(restartedContext, stateDir, "", "")
	if err != nil {
		stopRestarted()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopRestarted()
		restarted.WaitForShutdown()
	})

	status, err := restarted.Status(receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}

	return status
}

func TestShutdownRecordsRequestOutcomeForEveryRuntime(t *testing.T) {
	t.Parallel()
	for _, runtime := range []Runtime{RuntimeCodex, RuntimeOpenCode, RuntimeClaudeCode} {
		t.Run(string(runtime), func(t *testing.T) {
			t.Run("a turn that completed as the service stopped is completed", func(t *testing.T) {
				status := runUntilShutdown(t, runtime, func(worker.Request) (worker.Session, string, error) {
					return shutdownSession{reusable: true}, "Final reply.", nil
				})
				if status.Status != completed || status.Reply != "Final reply." {
					t.Fatalf("recovered request = %+v, want completed with the final reply", status)
				}
			})

			t.Run("a turn the shutdown cut short is interrupted", func(t *testing.T) {
				status := runUntilShutdown(t, runtime, func(req worker.Request) (worker.Session, string, error) {
					return shutdownSession{}, "", worker.MarkInterrupted(req, req.Service.Err())
				})
				if status.Status != interrupted {
					t.Fatalf("recovered request = %+v, want interrupted", status)
				}
			})

			t.Run("a session that could not reopen is interrupted without a session", func(t *testing.T) {
				status := runUntilShutdown(t, runtime, func(req worker.Request) (worker.Session, string, error) {
					return nil, "", worker.MarkInterrupted(req, req.Service.Err())
				})
				if status.Status != interrupted {
					t.Fatalf("recovered request = %+v, want interrupted", status)
				}
			})

			t.Run("an unrelated failure stays failed", func(t *testing.T) {
				status := runUntilShutdown(t, runtime, func(worker.Request) (worker.Session, string, error) {
					return nil, "", errors.New("the provider rejected the request")
				})
				if status.Status != failed {
					t.Fatalf("recovered request = %+v, want failed", status)
				}
			})
		})
	}
}
