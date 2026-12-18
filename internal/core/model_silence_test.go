package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const silenceActivityPrefix = "No answer from the model provider for "

// silenceThreshold keeps the tests fast; the service defaults to two minutes.
const silenceThreshold = 60 * time.Millisecond

// silenceBackend runs one request that a test drives: every value sent on
// script runs against the request's observers, and closing it ends the
// request.
type silenceBackend struct {
	script chan func(worker.Request)
}

func (silenceBackend) PreparesAtStart() bool { return false }

func (silenceBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b silenceBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	for {
		select {
		case step, ok := <-b.script:
			if !ok {
				return shutdownSession{}, "done", nil
			}
			step(req)
		case <-req.Cancel.Done():
			return shutdownSession{}, "", nil
		}
	}
}

type silenceFixture struct {
	t       *testing.T
	service *Service
	script  chan func(worker.Request)
	receipt Receipt
	endOnce sync.Once
}

func startSilenceFixture(t *testing.T, runtime Runtime) *silenceFixture {
	t.Helper()
	backend := silenceBackend{script: make(chan func(worker.Request))}
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.SetSilenceThreshold(silenceThreshold)
	service.backends.Register(worker.Runtime(runtime), backend)
	f := &silenceFixture{t: t, service: service, script: backend.script}
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})

	f.receipt, err = service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: runtime, Task: "Review the code."})
	if err != nil {
		t.Fatal(err)
	}

	return f
}

// do runs a step inside the backend and waits until it ran.
func (f *silenceFixture) do(step func(worker.Request)) {
	f.t.Helper()
	ran := make(chan struct{})
	select {
	case f.script <- func(req worker.Request) { step(req); close(ran) }:
		<-ran
	case <-time.After(5 * time.Second):
		f.t.Fatal("the request did not reach the backend")
	}
}

func (f *silenceFixture) activity() string {
	for _, current := range f.service.List().Workers {
		if current.ID == f.receipt.WorkerID {
			return current.LatestActivity
		}
	}

	return ""
}

func (f *silenceFixture) waitForActivity(match func(string) bool) string {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if activity := f.activity(); match(activity) {
			return activity
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatalf("the activity never matched; it is %q", f.activity())
	return ""
}

func isSilence(activity string) bool { return strings.HasPrefix(activity, silenceActivityPrefix) }

// stayQuiet asserts that the worker does not show the silence for several
// thresholds.
func (f *silenceFixture) stayQuiet() {
	f.t.Helper()
	time.Sleep(5 * silenceThreshold)
	if activity := f.activity(); isSilence(activity) {
		f.t.Fatalf("the worker shows silence although the model is not expected to answer: %q", activity)
	}
}

func TestWorkerShowsAModelProviderThatStaysSilentAndClearsItOnTheNextEvent(t *testing.T) {
	for _, runtime := range []Runtime{RuntimeCodex, RuntimeOpenCode, RuntimeClaudeCode} {
		t.Run(string(runtime), func(t *testing.T) {
			f := startSilenceFixture(t, runtime)
			f.do(func(req worker.Request) { req.PromptSent() })

			shown := f.waitForActivity(isSilence)
			status, err := f.service.Status(f.receipt.RequestID)
			if err != nil || status.ModelSilence == nil || status.ModelSilence.Message == "" ||
				!strings.HasPrefix(status.ModelSilence.Message, silenceActivityPrefix) {
				t.Fatalf("status = %+v, %v; want the silence in the status", status.ModelSilence, err)
			}
			if status.ModelSilence.Seconds < 0 || status.ModelSilence.Seconds > 5 {
				t.Fatalf("status reports %d s since the last event", status.ModelSilence.Seconds)
			}
			t.Logf("worker shows %q", shown)

			f.do(func(req worker.Request) { req.ObserveEvent() })
			if activity := f.activity(); activity != "working" {
				t.Fatalf("activity after the next event = %q, want working", activity)
			}
			status, _ = f.service.Status(f.receipt.RequestID)
			if status.ModelSilence != nil {
				t.Fatalf("status after the next event = %+v, want no silence", status.ModelSilence)
			}

			// The silence is measured again from that event.
			f.waitForActivity(isSilence)
			close(f.script)
		})
	}
}

func TestSilenceTextCountsWholeMinutesOnceItPassesOne(t *testing.T) {
	t.Parallel()
	for quiet, want := range map[time.Duration]string{
		2 * time.Second:                       "No answer from the model provider for 2 s",
		59*time.Second + 900*time.Millisecond: "No answer from the model provider for 59 s",
		2 * time.Minute:                       "No answer from the model provider for 2 min",
		3*time.Minute + 59*time.Second:        "No answer from the model provider for 3 min",
	} {
		if got := silenceActivity(quiet); got != want {
			t.Errorf("silenceActivity(%v) = %q, want %q", quiet, got, want)
		}
	}
}

func TestSilenceIsNotShownWhileACommandRunsWithoutOutput(t *testing.T) {
	f := startSilenceFixture(t, RuntimeCodex)
	f.do(func(req worker.Request) {
		req.PromptSent()
		req.ObserveEvent()
		req.ObserveTool(runtime.ToolUpdate{
			TurnID: "turn", ItemID: "call", Kind: "exec", Call: "sleep 600", Activity: "Running sleep 600", Status: "running",
		})
	})
	f.stayQuiet()
	if activity := f.activity(); activity != "Running sleep 600" {
		t.Fatalf("activity while the command runs = %q", activity)
	}
	if status, _ := f.service.Status(f.receipt.RequestID); status.ModelSilence != nil {
		t.Fatalf("status = %+v, want no silence while a command runs", status.ModelSilence)
	}

	// Once the command ends the model owes the next answer.
	f.do(func(req worker.Request) {
		req.ObserveEvent()
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "call", Activity: "Ran sleep 600", Status: "completed"})
	})
	f.waitForActivity(isSilence)
	close(f.script)
}

func TestSilenceIsNotShownWhileTheWorkerWaitsForTheUser(t *testing.T) {
	f := startSilenceFixture(t, RuntimeCodex)
	decided := make(chan runtime.Decision, 1)
	f.do(func(req worker.Request) {
		req.PromptSent()
		req.ObserveEvent()
		req.Approvals.Pending("server-1", runtime.Operation{ItemID: "call", Kind: "command", Command: "git push", Purpose: "test", Rights: "once"},
			func(decision runtime.Decision) error { decided <- decision; return nil })
	})
	f.stayQuiet()

	var approvalID string
	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil || len(status.Approvals) != 1 || status.ModelSilence != nil {
		t.Fatalf("status = %+v, %v; want one pending approval and no silence", status, err)
	}
	approvalID = status.Approvals[0].ID
	if err := f.service.DecideApproval(approvalID, DecisionAllow); err != nil {
		t.Fatal(err)
	}
	<-decided

	// The wait for the user does not count as the model's silence, so the
	// clock starts again at the decision.
	f.waitForActivity(isSilence)
	close(f.script)
}

func TestSilenceDoesNotOverwriteTheActivityOfACanceledRequest(t *testing.T) {
	f := startSilenceFixture(t, RuntimeOpenCode)
	f.do(func(req worker.Request) { req.PromptSent() })
	f.waitForActivity(isSilence)

	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Wait(t.Context(), f.receipt.RequestID); err != nil {
		t.Fatal(err)
	}
	if activity := f.activity(); isSilence(activity) {
		t.Fatalf("a finished request still shows %q", activity)
	}
}

func TestASlowSessionOpenIsNotShownAsSilence(t *testing.T) {
	for _, runtime := range []Runtime{RuntimeCodex, RuntimeOpenCode, RuntimeClaudeCode} {
		t.Run(string(runtime), func(t *testing.T) {
			// The backend has not sent the prompt yet: it is still opening
			// its session, which can take a while (sandbox, resume).
			f := startSilenceFixture(t, runtime)
			time.Sleep(5 * silenceThreshold)
			if activity := f.activity(); isSilence(activity) {
				t.Errorf("the worker shows silence while its session opens: %q", activity)
			}
			if status, _ := f.service.Status(f.receipt.RequestID); status.ModelSilence != nil {
				t.Errorf("status = %+v, want no silence while the session opens", status.ModelSilence)
			}

			// From the prompt on, the model owes an answer.
			f.do(func(req worker.Request) { req.PromptSent() })
			f.waitForActivity(isSilence)
			close(f.script)
		})
	}
}
