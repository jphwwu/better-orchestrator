package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// stopSession is a session whose fate at a cancel stopBackend decides, like
// OpenCode's: kept, ended by Better Orchestrator, or ended by the runtime.
type stopSession struct {
	id     int
	done   <-chan struct{}
	lost   atomic.Bool
	closed atomic.Bool
	ended  string
}

func (s *stopSession) Close()                         { s.closed.Store(true) }
func (s *stopSession) Reusable() bool                 { return !s.closed.Load() && !s.lost.Load() }
func (s *stopSession) StopBackgroundTerminals() error { return nil }
func (s *stopSession) StopEndedSession() string       { return s.ended }
func (s *stopSession) WaitForWork(work <-chan struct{}) bool {
	select {
	case <-work:
		return s.Reusable()
	case <-s.done:
		return false
	}
}

const (
	keepOnCancel = "keep"
	// killOnCancel is a cancel Better Orchestrator had to end the process
	// for: OpenCode did not answer it in time.
	killOnCancel = "kill"
	// endOnCancel is a runtime that ended its process itself.
	endOnCancel        = "end"
	endedOnCancelNotes = "OpenCode ended its process after session/cancel"
)

type stopRun struct {
	request worker.Request
	session *stopSession
}

type stopBackend struct {
	onCancel string
	runs     chan stopRun
	replies  chan string
	opened   *atomic.Int32
	done     <-chan struct{}
}

func (stopBackend) PreparesAtStart() bool                    { return false }
func (stopBackend) StopEndsSession(worker.Descriptor) string { return "" }

func (stopBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b stopBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	current, _ := session.(*stopSession)
	if current == nil {
		current = &stopSession{id: int(b.opened.Add(1)), done: b.done}
		if req.Descriptor.RecordSession != nil {
			if err := req.Descriptor.RecordSession(fmt.Sprintf("native-%d", current.id)); err != nil {
				return nil, "", err
			}
		}
	}
	req.PromptSent()
	b.runs <- stopRun{request: req, session: current}
	select {
	case reply := <-b.replies:
		return current, reply, nil
	case <-req.Cancel.Done():
		switch b.onCancel {
		case killOnCancel:
			current.lost.Store(true)
		case endOnCancel:
			current.lost.Store(true)
			current.ended = endedOnCancelNotes
		}
		return current, "Partial", nil
	case <-req.Service.Done():
		return current, "", worker.ErrInterrupted
	}
}

type stopFixture struct {
	*testing.T
	*Service
	backend stopBackend
	receipt Receipt
}

func startStopFixture(t *testing.T, onCancel, role string, stall time.Duration) *stopFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	service.SetStallLimit(stall)
	backend := stopBackend{onCancel: onCancel, runs: make(chan stopRun, 8), replies: make(chan string, 8),
		opened: new(atomic.Int32), done: t.Context().Done()}
	service.backends.Register(worker.Codex, backend)
	f := &stopFixture{T: t, Service: service, backend: backend}
	f.receipt, err = service.Start(StartInput{Repository: initStartupTestRepository(t), Role: role, Task: "First task"})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *stopFixture) run() stopRun {
	f.Helper()
	select {
	case run := <-f.backend.runs:
		return run
	case <-time.After(10 * time.Second):
		fatalWithStacks(f, "timed out waiting for a request to run")
	}
	return stopRun{}
}

// cancelAndFollowUp cancels the running request and returns the run of a
// follow-up.
func (f *stopFixture) cancelAndFollowUp() stopRun {
	f.Helper()
	if _, err := f.CancelSessionWorker(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		f.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.Context(), 10*time.Second)
	defer cancel()
	if status, err := f.WaitStatus(ctx, f.receipt.RequestID); err != nil || status.Status != canceled {
		f.Fatalf("canceled request = %+v, %v", status, err)
	}
	if _, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Follow-up"}, Coordinator); err != nil {
		f.Fatal(err)
	}
	return f.run()
}

func TestFollowUpAfterACancelRunsInTheKeptSession(t *testing.T) {
	for _, role := range []string{readOnly, writing} {
		t.Run(role, func(t *testing.T) {
			f := startStopFixture(t, keepOnCancel, role, 0)
			first := f.run()

			follow := f.cancelAndFollowUp()
			if follow.session != first.session || follow.request.Descriptor.ResumeSessionID != "" {
				t.Fatalf("follow-up ran in session %d (resume %q), want the kept session %d",
					follow.session.id, follow.request.Descriptor.ResumeSessionID, first.session.id)
			}
		})
	}
}

// A process the service had to end after the cancel: a read-only worker
// resumes its stored session, a writer gets a new one with excerpts.
func TestFollowUpAfterAnEndedProcessResumesOnlyAReadOnlySession(t *testing.T) {
	for _, test := range []struct {
		role, resume string
	}{
		{readOnly, "native-1"},
		{writing, ""},
	} {
		t.Run(test.role, func(t *testing.T) {
			f := startStopFixture(t, killOnCancel, test.role, 0)
			first := f.run()

			follow := f.cancelAndFollowUp()
			if follow.session == first.session || !first.session.closed.Load() {
				t.Fatal("the follow-up must open a new session once the old one is closed")
			}
			if got := follow.request.Descriptor.ResumeSessionID; got != test.resume {
				t.Fatalf("resume = %q, want %q", got, test.resume)
			}
		})
	}
}

// A stalled session may carry its fault into the follow-up, so a cancel of
// a stalled request ends it and the follow-up starts fresh, with excerpts.
func TestCancelOfAStalledRequestStartsTheFollowUpInAFreshSession(t *testing.T) {
	for _, role := range []string{readOnly, writing} {
		t.Run(role, func(t *testing.T) {
			f := startStopFixture(t, keepOnCancel, role, stallLimit)
			first := f.run()
			deadline := time.Now().Add(5 * time.Second)
			for status, _ := f.Status(f.receipt.RequestID); status.Stalled == nil; status, _ = f.Status(f.receipt.RequestID) {
				if time.Now().After(deadline) {
					t.Fatal("the request did not stall")
				}
				time.Sleep(5 * time.Millisecond)
			}

			follow := f.cancelAndFollowUp()
			if follow.session == first.session || !first.session.closed.Load() {
				t.Fatal("the stalled session must end with the cancel")
			}
			if got := follow.request.Descriptor.ResumeSessionID; got != "" {
				t.Fatalf("resume = %q, want a fresh session", got)
			}
			if !strings.Contains(follow.request.History, "First task") {
				t.Fatalf("the fresh session lacks the excerpts: %q", follow.request.History)
			}
		})
	}
}

// A runtime that ends its session on a cancel shows it at the first one:
// the follow-up opens a new session, and interrupt & send is off for the
// worker with what was observed as the reason.
func TestRuntimeThatEndsItsSessionOnACancelTurnsInterruptOff(t *testing.T) {
	f := startStopFixture(t, endOnCancel, readOnly, 0)
	first := f.run()

	follow := f.cancelAndFollowUp()
	if follow.session == first.session || follow.request.Descriptor.ResumeSessionID != "" {
		t.Fatalf("follow-up session %d, resume %q; want a new session as before", follow.session.id, follow.request.Descriptor.ResumeSessionID)
	}
	if listed := f.ListWorkers("", true).Workers[0]; !strings.Contains(listed.InterruptUnavailable, endedOnCancelNotes) {
		t.Fatalf("interrupt unavailable = %q, want the observation", listed.InterruptUnavailable)
	}
	_, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Interrupting", Delivery: DeliveryInterrupt}, Coordinator)
	if !errors.Is(err, ErrInterruptRefused) || !strings.Contains(err.Error(), endedOnCancelNotes) {
		t.Fatalf("interrupt = %v, want a refusal with the observation", err)
	}
}
