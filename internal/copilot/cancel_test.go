package copilot

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// running is a request that runs in the background until its turn streamed
// a reply.
type running struct {
	done   chan struct{}
	cancel context.CancelFunc
	// session, reply and err are what Run returned, once done closed.
	session worker.Session
	reply   string
	err     error
}

// startRunning runs task on session and returns once the turn streamed its
// first reply.
func (o *observed) startRunning(t *testing.T, f *fixture, session worker.Session, d worker.Descriptor, task string, steering *worker.Steering) *running {
	t.Helper()
	cancelRequest, cancel := context.WithCancel(t.Context())
	request := o.request(f, d, task, cancelRequest)
	request.Steering = steering
	replied := make(chan struct{})
	request.ObserveReply = func(string) {
		select {
		case <-replied:
		default:
			close(replied)
		}
	}
	run := &running{done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(run.done)
		run.session, run.reply, run.err = Backend{}.Run(session, request)
	}()
	select {
	case <-replied:
	case <-run.done:
		t.Fatalf("the request ended before it streamed a reply: %q, %v", run.reply, run.err)
	case <-time.After(10 * time.Second):
		t.Fatal("the request streamed no reply")
	}
	return run
}

// wait waits until Run returned.
func (r *running) wait(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(within):
		t.Fatalf("Run did not return within %s", within)
	}
}

// openWorker opens a read-only worker's session on the fake.
func (f *fixture) openWorker(t *testing.T) (worker.Session, worker.Descriptor) {
	t.Helper()
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	return session, d
}

// methods are the methods of the messages the fake received, in order.
func (f *fixture) methods() []string {
	var methods []string
	for _, entry := range f.entries() {
		if entry.Method != "" {
			methods = append(methods, entry.Method)
		}
	}
	return methods
}

// A canceled request ends Copilot, and the next one goes on in its session in a
// new process.
func TestCanceledRequestEndsCopilotAndTheNextOneLoadsItsSession(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	var seen observed

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, nil)
	run.cancel()
	run.wait(t, 3*time.Second)
	if run.err != nil || !strings.Contains(run.reply, "Waiting.") {
		t.Fatalf("canceled request = %q, %v", run.reply, run.err)
	}
	if run.session.Reusable() || !run.session.(*Session).RestoresAfterStop() {
		t.Fatal("the process goes on, or its session is given up")
	}
	if slices.ContainsFunc(seen.usage, func(usage worker.RequestUsage) bool { return usage.Final }) {
		t.Errorf("a canceled request reported final tokens: %+v", seen.usage)
	}

	_, reply, err := Backend{}.Run(run.session, seen.request(f, d, "Continue.", t.Context()))
	if err != nil || !strings.Contains(reply, "Answer: Continue.") {
		t.Fatalf("next request = %q, %v", reply, err)
	}
	if starts, loads := f.starts(), f.loads(); len(starts) != 2 || len(loads) != 1 {
		t.Fatalf("%d Copilot processes and %d loads, want the session loaded in a second one", len(starts), len(loads))
	}
	if prompts := f.prompts(); prompts[len(prompts)-1] != "Continue." {
		t.Errorf("the next prompt carries excerpts although the session stayed: %q", prompts[len(prompts)-1])
	}
	if !slices.Contains(f.methods(), "session/cancel") {
		t.Errorf("no session/cancel was sent: %v", f.methods())
	}
}

// shortCancelLimit shortens the wait for the answer to session/cancel.
func shortCancelLimit(t *testing.T) {
	previous := cancelAnswerLimit
	cancelAnswerLimit = 300 * time.Millisecond
	t.Cleanup(func() { cancelAnswerLimit = previous })
}

func TestCancelThatCopilotDoesNotAnswerInTimeEndsTheProcess(t *testing.T) {
	shortCancelLimit(t)
	f := newFixture(t, copilottest.IgnoreCancel)
	session, d := f.openWorker(t)
	pid := f.starts()[0].PID
	var seen observed

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, nil)
	run.cancel()
	run.wait(t, 3*time.Second)
	if run.err != nil || run.session.Reusable() {
		t.Fatalf("canceled request = %v, reusable %v; want the process ended", run.err, run.session.Reusable())
	}
	waitGone(t, pid, time.Second)
}

// As TestCancelRetiresSessionWithBlockedPrompt for OpenCode: a Copilot that
// stopped reading its input cannot block the cancel.
func TestCancelWhileCopilotsInputIsFullEndsTheProcessWithoutHanging(t *testing.T) {
	f := newFixture(t, copilottest.StopReading)
	session, d := f.openWorker(t)
	pid := f.starts()[0].PID
	var seen observed

	cancelRequest, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	var spent worker.Session
	go func() {
		var err error
		spent, _, err = Backend{}.Run(session, seen.request(f, d, strings.Repeat("a", 1<<20), cancelRequest))
		done <- err
	}()
	time.AfterFunc(50*time.Millisecond, cancel)

	select {
	case err := <-done:
		if err != nil || spent.Reusable() {
			t.Fatalf("the canceled request must end the process: reusable %v, err %v", spent.Reusable(), err)
		}
	case <-time.After(time.Second):
		t.Fatal("the cancel left the request blocked writing to Copilot")
	}
	waitGone(t, pid, time.Second)
}

func TestPermissionRequestAfterTheCancelIsAnsweredCancelledAndRunsNothing(t *testing.T) {
	f := newFixture(t, copilottest.PermissionAfterCancel)
	session, d := f.openWorker(t)
	var seen observed

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, nil)
	run.cancel()
	run.wait(t, 3*time.Second)
	if run.err != nil {
		t.Fatalf("canceled request = %v", run.err)
	}

	var answers []string
	for _, entry := range f.entries() {
		if entry.Method == "" && entry.Result != nil {
			answers = append(answers, string(entry.Result))
		}
	}
	if len(answers) != 1 || answers[0] != `{"outcome":{"outcome":"cancelled"}}` {
		t.Fatalf("answers to the permission request = %q, want one cancelled", answers)
	}
	if strings.Contains(run.reply, "rm -rf build") {
		t.Errorf("the reply names the canceled permission as refused: %q", run.reply)
	}
}

func TestFormAfterTheCancelIsAnsweredCancel(t *testing.T) {
	f := newFixture(t, copilottest.ElicitationAfterCancel)
	session, d := f.openWorker(t)
	var seen observed

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, nil)
	run.cancel()
	run.wait(t, 3*time.Second)
	if run.err != nil {
		t.Fatalf("canceled request = %v", run.err)
	}

	var answers []string
	for _, entry := range f.entries() {
		if entry.Method == "" && entry.Result != nil {
			answers = append(answers, string(entry.Result))
		}
	}
	if len(answers) != 1 || answers[0] != `{"action":"cancel"}` {
		t.Fatalf("answers to the form = %q, want one cancel", answers)
	}
}

func TestLateUpdateOfTheCanceledTurnBelongsToTheCanceledRequest(t *testing.T) {
	f := newFixture(t, copilottest.SlowCancel)
	session, d := f.openWorker(t)
	var seen observed

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, nil)
	run.cancel()
	run.wait(t, 3*time.Second)
	if !slices.ContainsFunc(seen.tools, func(update runtime.ToolUpdate) bool { return update.ItemID == "late-tool" }) {
		t.Fatalf("the late step is missing from the canceled request: %+v", seen.tools)
	}
}

// Copilot saves the end of a canceled turn a moment after its answer. Without
// it the next session/load would miss the step that was canceled.
func TestCanceledCopilotHasTimeToSaveItsSession(t *testing.T) {
	f := newFixture(t, copilottest.SaveAfterCancel)
	session, d := f.openWorker(t)
	var seen observed
	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, nil)
	run.cancel()
	run.wait(t, 3*time.Second)
	if run.err != nil || run.session.Reusable() {
		t.Fatalf("canceled request = %v, reusable %v", run.err, run.session.Reusable())
	}
	data, err := os.ReadFile(f.log)
	if err != nil || !strings.Contains(string(data), `"saved":true`) {
		t.Errorf("Copilot ended before it had saved the session: %v", err)
	}
	final := seen.final()
	if _, own := final["own-tool"]; own || final["late-tool"].Status != "completed" {
		t.Errorf("steps = %+v, want the late result of the request's step only", final)
	}
}
