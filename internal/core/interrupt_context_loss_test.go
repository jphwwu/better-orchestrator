package core

import (
	"context"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// processEndingBackend is a runtime whose process the stop of a turn ends without
// saying why, as when it does not answer the cancel in time and the service
// ends it. Its next session is a new one with excerpts, as for Codex and
// Claude Code.
type processEndingBackend struct{ interruptBackend }

func (b processEndingBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	session, reply, err := b.interruptBackend.Run(session, req)
	if req.Cancel.Err() != nil {
		session.Close()
	}
	return session, reply, err
}

// resumingEndingBackend is processEndingBackend for a runtime that resumes the
// stored session, as OpenCode and Copilot CLI do.
type resumingEndingBackend struct{ processEndingBackend }

func (resumingEndingBackend) ResumesStoredSession() bool { return true }

// startReadOnlyInterruptFixture starts a read-only worker on backend and
// waits until its first request runs.
func startReadOnlyInterruptFixture(t *testing.T, backend worker.Backend, inner interruptBackend) *interruptFixture {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	service.backends.Register(worker.Codex, backend)
	f := &interruptFixture{T: t, Service: service, backend: inner, owner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Context loss project"}}
	input := StartInput{Repository: initStartupTestRepository(t), Role: readOnly, WorkerOwner: f.owner, Task: "First task"}
	if f.receipt, err = service.Start(input); err != nil {
		t.Fatal(err)
	}
	f.run()
	return f
}

// An interrupt whose stop ends a read-only worker's process reports the
// context loss unless the runtime really resumes the stored session.
func TestInterruptThatEndsTheProcessReportsTheContextLossUnlessTheRuntimeResumes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		backend  func(interruptBackend) worker.Backend
		lossWant bool
	}{
		{name: "new session with excerpts", backend: func(inner interruptBackend) worker.Backend { return processEndingBackend{inner} }, lossWant: true},
		{name: "resumed session", backend: func(inner interruptBackend) worker.Backend { return resumingEndingBackend{processEndingBackend{inner}} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			inner := newInterruptBackend(t, "")
			f := startReadOnlyInterruptFixture(t, test.backend(inner), inner)

			interrupting := f.submit("Stop and do this.", DeliveryInterrupt)
			f.wait(f.receipt.RequestID)
			f.run()

			loss := f.status(interrupting.RequestID).ContextLoss
			if (loss != nil) != test.lossWant {
				t.Fatalf("context_loss = %+v, want one: %v", loss, test.lossWant)
			}
			if loss != nil && loss.ResendRequestID != f.receipt.RequestID {
				t.Fatalf("context_loss = %+v, want it to name the interrupted request %s", loss, f.receipt.RequestID)
			}
		})
	}
}

// The real backends say whether their next session resumes the stored one,
// which decides context_loss, and whether a message sent now always stays in
// the running turn, which decides whether the step limit asks.
func TestTheBackendsSayWhetherTheyResumeAndWhetherSteeringStaysInTheTurn(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	backends := defaultBackends(service)
	for _, test := range []struct {
		runtime              worker.Runtime
		resumes, staysInTurn bool
	}{
		{runtime: worker.Codex, staysInTurn: true},
		{runtime: worker.ClaudeCode},
		{runtime: worker.OpenCode, resumes: true},
		{runtime: worker.Runtime(RuntimeCopilot), resumes: true},
	} {
		backend, err := backends.Lookup(test.runtime)
		if err != nil {
			t.Fatal(err)
		}
		resumer, ok := backend.(worker.StoredSessionResumer)
		if resumes := ok && resumer.ResumesStoredSession(); resumes != test.resumes {
			t.Errorf("%s resumes the stored session: %v, want %v", test.runtime, resumes, test.resumes)
		}
		bound, ok := backend.(worker.TurnBoundSteering)
		if stays := ok && bound.SteeringStaysInTurn(); stays != test.staysInTurn {
			t.Errorf("%s keeps messages sent now in the turn: %v, want %v", test.runtime, stays, test.staysInTurn)
		}
	}
}
