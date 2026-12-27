package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// stepLimitFixture is a read-only worker with a step limit whose first
// request runs; turn is that request as the runtime got it.
type stepLimitFixture struct {
	*interruptFixture
	turn interruptRun
	stop func()
}

// startStepLimitFixture starts a read-only worker with max_steps on a service
// over stateDir whose runtime is backend, and waits until its first request
// runs.
func startStepLimitFixture(t *testing.T, stateDir string, maxSteps int, backend worker.Backend, inner interruptBackend) *stepLimitFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stop := func() { cancel(); service.WaitForShutdown() }
	t.Cleanup(stop)
	service.backends.Register(worker.Codex, backend)
	f := &interruptFixture{T: t, Service: service, backend: inner, owner: WorkerOwner{OwnerID: "owner", OwnerLabel: "Step limit project"}}
	input := StartInput{Repository: initStartupTestRepository(t), Role: readOnly, MaxSteps: &maxSteps, WorkerOwner: f.owner, Task: "Scan the code"}
	if f.receipt, err = service.Start(input); err != nil {
		t.Fatal(err)
	}
	return &stepLimitFixture{interruptFixture: f, turn: f.run(), stop: stop}
}

// startStepLimitNow is startStepLimitFixture on a runtime that takes
// messages into the running turn through deliver, or says why it cannot.
func startStepLimitNow(t *testing.T, maxSteps int, unsupported string, deliver func(context.Context, string) error) *stepLimitFixture {
	t.Helper()
	backend := nowBackend{interruptBackend: newInterruptBackend(t, ""), unsupported: unsupported, steered: make(chan string, 8), deliver: deliver}
	return startStepLimitFixture(t, t.TempDir(), maxSteps, backend, backend.interruptBackend)
}

// step reports one more tool step of the runtime.
func (f *stepLimitFixture) step(n int) {
	f.Helper()
	f.turn.request.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: fmt.Sprintf("step-%d", n), Kind: "exec", Call: "rg secret", Status: completed})
}

// stepLimitGroups are the steps that show the step limit.
func stepLimitGroups(request Request) []ToolGroup {
	var groups []ToolGroup
	for _, group := range request.ToolGroups {
		if group.Kind == stepLimitKind {
			groups = append(groups, group)
		}
	}
	return groups
}

// collectingDelivery passes every message to sent and confirms it.
func collectingDelivery(sent chan string) func(context.Context, string) error {
	return func(_ context.Context, text string) error {
		sent <- text
		return nil
	}
}

func TestStepLimitAsksAReadOnlyWorkerOnceForItsResult(t *testing.T) {
	t.Parallel()
	sent := make(chan string, 8)
	f := startStepLimitNow(t, 2, "", collectingDelivery(sent))

	f.step(1)
	select {
	case text := <-sent:
		t.Fatalf("the worker was asked after one step: %q", text)
	case <-time.After(200 * time.Millisecond):
	}
	f.step(2)
	var prompt string
	select {
	case prompt = <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker was not asked for its result at the step limit")
	}
	f.step(3)
	f.step(4)
	f.backend.replies <- "Partial result: two findings"
	done := f.wait(f.receipt.RequestID)

	if !strings.Contains(prompt, "2 steps") || !strings.Contains(prompt, "result so far") {
		t.Fatalf("prompt = %q, want the limit and a request for the result so far", prompt)
	}
	select {
	case text := <-sent:
		t.Fatalf("the worker was asked a second time: %q", text)
	default:
	}
	if done.Status != completed || done.Reply != "Partial result: two findings" {
		t.Fatalf("request = %s %q", done.Status, done.Reply)
	}
	limit := done.StepLimit
	if limit == nil || limit.MaxSteps != 2 || limit.Outcome != StepLimitAsked || limit.ReachedAt.IsZero() {
		t.Fatalf("step_limit = %+v, want the limit of 2 that asked the worker", limit)
	}
	if len(done.SentNow) != 1 || done.SentNow[0].Sender != ServiceActor || done.SentNow[0].Text != prompt {
		t.Fatalf("sent_now = %+v, want the service's one request", done.SentNow)
	}
	if groups := stepLimitGroups(done.Request); len(groups) != 1 || groups[0].Status != completed || !strings.Contains(groups[0].Output, "asked") {
		t.Fatalf("step limit steps = %+v, want one completed step that says the worker was asked", groups)
	}
	if done.MaxSteps == nil || *done.MaxSteps != 2 {
		t.Fatalf("status max_steps = %v, want 2", done.MaxSteps)
	}
}

func TestStepLimitWithoutASendPathShowsANotice(t *testing.T) {
	t.Parallel()
	f := startStepLimitNow(t, 1, "this version cannot take messages mid-turn", nil)

	f.step(1)
	f.step(2)
	f.backend.replies <- "Done"
	done := f.wait(f.receipt.RequestID)

	limit := done.StepLimit
	if limit == nil || limit.Outcome != StepLimitNotAsked || !strings.Contains(limit.Note, "this version cannot take messages mid-turn") {
		t.Fatalf("step_limit = %+v, want a notice that names why the worker was not asked", limit)
	}
	if len(done.SentNow) != 0 || done.Status != completed {
		t.Fatalf("request = %s, sent_now %+v; want it completed with nothing sent", done.Status, done.SentNow)
	}
	if groups := stepLimitGroups(done.Request); len(groups) != 1 || !strings.Contains(groups[0].Output, "not asked") {
		t.Fatalf("step limit steps = %+v, want the notice as one step", groups)
	}
}

func TestStepLimitWhoseRuntimeDoesNotAnswerIsUnknown(t *testing.T) {
	previous := sendNowTimeout
	sendNowTimeout = 100 * time.Millisecond
	t.Cleanup(func() { sendNowTimeout = previous })
	gate := newGatedDelivery()
	f := startStepLimitNow(t, 1, "", gate.deliver)

	f.step(1)
	gate.awaitStart(t)
	f.backend.replies <- "Done"
	done := f.wait(f.receipt.RequestID)

	limit := done.StepLimit
	if limit == nil || limit.Outcome != StepLimitUnknown || !strings.Contains(limit.Note, "did not answer") {
		t.Fatalf("step_limit = %+v, want an unknown outcome", limit)
	}
	if len(done.SentNow) != 0 {
		t.Fatalf("an unconfirmed request was recorded: %+v", done.SentNow)
	}
}

// A turn that ends while the service asks waits for the answer, so the
// outcome is part of the request before its reply is delivered.
func TestStepLimitReachedAsTheTurnEndsIsRecordedBeforeTheReply(t *testing.T) {
	t.Parallel()
	gate := newGatedDelivery()
	f := startStepLimitNow(t, 1, "", gate.deliver)

	f.step(1)
	gate.awaitStart(t)
	f.backend.replies <- "Done"
	select {
	case <-f.requests[f.receipt.RequestID].done:
		t.Fatal("the request finished while the service asked for the result")
	case <-time.After(300 * time.Millisecond):
	}
	gate.release <- worker.ErrNoRunningTurn
	done := f.wait(f.receipt.RequestID)

	limit := done.StepLimit
	if done.Status != completed || limit == nil || limit.Outcome != StepLimitNotAsked || !strings.Contains(limit.Note, "no turn") {
		t.Fatalf("request = %s, step_limit = %+v; want the refusal recorded", done.Status, limit)
	}
	if groups := stepLimitGroups(done.Request); len(groups) != 1 || groups[0].Status != completed {
		t.Fatalf("step limit steps = %+v", groups)
	}
}

// A request that is being canceled is not asked for its result.
func TestStepLimitDoesNotAskACanceledRequest(t *testing.T) {
	t.Parallel()
	sent, release := make(chan string, 8), make(chan struct{})
	inner := newInterruptBackend(t, "")
	inner.finishCancel = release
	backend := nowBackend{interruptBackend: inner, deliver: collectingDelivery(sent)}
	f := startStepLimitFixture(t, t.TempDir(), 1, backend, inner)
	if _, err := f.Cancel(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}

	f.step(1)

	select {
	case text := <-sent:
		t.Fatalf("a canceled request was asked: %q", text)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if done := f.wait(f.receipt.RequestID); done.StepLimit != nil {
		t.Fatalf("step_limit = %+v, want none for a canceled request", done.StepLimit)
	}
}

// A service that stops while it asks leaves the outcome unknown, and after
// the restart the interrupted request shows it and is not asked again.
func TestStepLimitAcrossAServiceRestart(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	entered := make(chan struct{}, 1)
	backend := nowBackend{interruptBackend: newInterruptBackend(t, ""), deliver: func(ctx context.Context, _ string) error {
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}}
	f := startStepLimitFixture(t, stateDir, 1, backend, backend.interruptBackend)

	f.step(1)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker was not asked for its result at the step limit")
	}
	f.stop()

	restarted := restartService(t, stateDir)
	status, err := restarted.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	limit := status.StepLimit
	if limit == nil || limit.Outcome != StepLimitUnknown || !strings.Contains(limit.Note, "service stopped") {
		t.Fatalf("step_limit after the restart = %+v, want an unknown outcome", limit)
	}
	groups := stepLimitGroups(status.Request)
	if len(groups) != 1 || slices.Contains([]string{toolRunning, ""}, groups[0].Status) {
		t.Fatalf("step limit steps after the restart = %+v, want one that no longer runs", groups)
	}
}

func TestStepLimitIsAReadOnlyStartOption(t *testing.T) {
	t.Parallel()
	service := newProfileTestService(t, t.Context(), t.TempDir())
	steps, none := 25, 0
	for _, test := range []struct {
		name    string
		options WorkerStartOptions
		refusal string
	}{
		{name: "writer", options: WorkerStartOptions{Role: writing, MaxSteps: &steps}, refusal: "read-only"},
		{name: "zero", options: WorkerStartOptions{MaxSteps: &none}, refusal: "at least 1"},
	} {
		if _, err := service.PreviewWorkerStart(test.options); err == nil || !strings.Contains(err.Error(), test.refusal) {
			t.Errorf("%s: preview = %v, want a refusal naming %q", test.name, err, test.refusal)
		}
	}
	preview, err := service.PreviewWorkerStart(WorkerStartOptions{MaxSteps: &steps})
	if err != nil || preview.MaxSteps == nil || *preview.MaxSteps != 25 {
		t.Fatalf("preview = %+v, %v; want max_steps 25", preview.MaxSteps, err)
	}
}

// A retry of a failed request runs with its own step limit: the request for
// the result sent into the failed run is not repeated.
func TestRetryDoesNotRepeatTheStepLimitRequest(t *testing.T) {
	t.Parallel()
	sent := make(chan string, 8)
	f := startStepLimitNow(t, 1, "", collectingDelivery(sent))
	f.step(1)
	<-sent
	f.backend.failures <- errors.New("the model failed")
	if failedStatus := f.wait(f.receipt.RequestID); failedStatus.Status != failed || failedStatus.StepLimit == nil {
		t.Fatalf("request = %s, step_limit %+v", failedStatus.Status, failedStatus.StepLimit)
	}

	retry, err := f.RetryFailedRequest(f.receipt.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	rerun := f.run()

	if !strings.Contains(rerun.request.Task, "Scan the code") || strings.Contains(rerun.request.Task, "step limit") {
		t.Fatalf("retry got %q, want the task without the request for the result", rerun.request.Task)
	}
	f.backend.replies <- "Done"
	if done := f.wait(retry.RequestID); done.StepLimit != nil || len(done.RepeatedSentNow) != 0 {
		t.Fatalf("retry step_limit = %+v, repeated_sent_now = %+v; want neither", done.StepLimit, done.RepeatedSentNow)
	}
}

// The coordinating agent sees what became of the step limit in every result
// it reads: status, wait and a bundle.
func TestStepLimitReachesTheCoordinator(t *testing.T) {
	t.Parallel()
	f := startStepLimitNow(t, 1, "this version cannot take messages mid-turn", nil)
	f.step(1)
	f.backend.replies <- "Done"
	done := f.wait(f.receipt.RequestID)

	for name, result := range map[string]CoordinatorRequest{
		"status": done.CoordinatorResult(false), "tool groups": done.CoordinatorResult(true), "bundle": done.CoordinatorBundleResult(false),
	} {
		wire, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		var read struct {
			StepLimit *StepLimit `json:"step_limit"`
		}
		if err := json.Unmarshal(wire, &read); err != nil {
			t.Fatal(err)
		}
		if limit := read.StepLimit; limit == nil || limit.MaxSteps != 1 || limit.Outcome != StepLimitNotAsked || limit.Note == "" || limit.ReachedAt.IsZero() {
			t.Errorf("%s: step_limit = %+v, want the limit of 1 with its outcome and note", name, limit)
		}
	}
}

// The step limit never costs a turn of its own: a runtime that may run a
// message arriving as its turn ends as a new turn is not asked.
func TestStepLimitDoesNotAskARuntimeThatMayRunTheMessageAsATurnOfItsOwn(t *testing.T) {
	t.Parallel()
	sent := make(chan string, 8)
	backend := nowBackend{interruptBackend: newInterruptBackend(t, ""), lateTurns: true, deliver: collectingDelivery(sent)}
	f := startStepLimitFixture(t, t.TempDir(), 1, backend, backend.interruptBackend)

	f.step(1)
	f.step(2)
	f.backend.replies <- "Done"
	done := f.wait(f.receipt.RequestID)

	select {
	case text := <-sent:
		t.Fatalf("the worker was asked: %q", text)
	default:
	}
	limit := done.StepLimit
	if limit == nil || limit.Outcome != StepLimitNotAsked || !strings.Contains(limit.Note, "turn of its own") {
		t.Fatalf("step_limit = %+v, want not_asked with a notice that names the extra turn", limit)
	}
	if len(done.SentNow) != 0 || done.Status != completed || done.Reply != "Done" {
		t.Fatalf("request = %s %q, sent_now %+v; want it completed with nothing sent", done.Status, done.Reply, done.SentNow)
	}
}

// A runtime that confirms the request for the result while its delivery
// still runs, and then gives up on it, leaves the step limit asked, as
// sent_now shows: the delivery's late answer does not overwrite it.
func TestStepLimitConfirmedWhileItsDeliveryRunsStaysAsked(t *testing.T) {
	t.Parallel()
	gate := newGatedDelivery()
	f := startStepLimitNow(t, 1, "", gate.deliver)

	f.step(1)
	gate.awaitStart(t)
	f.lateSteering(f.receipt.RequestID).ConfirmLate(worker.SteeringMessage{Text: stepLimitPrompt(1)})
	gate.release <- fmt.Errorf("%w: the turn ended before the runtime echoed it", worker.ErrDeliveryUnconfirmed)
	f.backend.replies <- "Done"
	done := f.wait(f.receipt.RequestID)

	if len(done.SentNow) != 1 || !done.SentNow[0].ConfirmedLate || done.SentNow[0].Sender != ServiceActor {
		t.Fatalf("sent_now = %+v, want the request for the result, confirmed late", done.SentNow)
	}
	if limit := done.StepLimit; limit == nil || limit.Outcome != StepLimitAsked || !strings.Contains(limit.Note, "late") {
		t.Fatalf("step_limit = %+v, want asked, confirmed late", limit)
	}
	if groups := stepLimitGroups(done.Request); len(groups) != 1 || !strings.Contains(groups[0].Output, "asked") {
		t.Fatalf("step limit steps = %+v, want one that says the worker was asked", groups)
	}
}

// The note of an unknown outcome names the runtime's own reason, not a
// timeout that did not happen, and the note of a refusal speaks to the reader
// of step_limit, not to a sender of a message.
func TestStepLimitNotesNameWhatHappened(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, outcome string
		answer        error
		want, not     []string
	}{
		{name: "runtime ended", outcome: StepLimitUnknown,
			answer: fmt.Errorf("%w: OpenCode ended before it answered", worker.ErrDeliveryUnconfirmed),
			want:   []string{"OpenCode ended before it answered", "may or may not"}, not: []string{"within", "submission ID"}},
		{name: "runtime refused", outcome: StepLimitNotAsked,
			answer: errors.New("OpenCode refused the message (ACP code -32600)"),
			want:   []string{"ACP code -32600", "not asked"}, not: []string{"default delivery", "queue"}},
		{name: "no turn", outcome: StepLimitNotAsked, answer: worker.NoRunningTurn("noRunningTurn"),
			want: []string{"no turn", "noRunningTurn"}, not: []string{"default delivery", "try again"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			gate := newGatedDelivery()
			f := startStepLimitNow(t, 1, "", gate.deliver)
			f.step(1)
			gate.awaitStart(t)
			gate.release <- test.answer
			f.backend.replies <- "Done"
			limit := f.wait(f.receipt.RequestID).StepLimit

			if limit == nil || limit.Outcome != test.outcome {
				t.Fatalf("step_limit = %+v, want outcome %s", limit, test.outcome)
			}
			for _, want := range test.want {
				if !strings.Contains(limit.Note, want) {
					t.Errorf("note %q lacks %q", limit.Note, want)
				}
			}
			for _, not := range test.not {
				if strings.Contains(limit.Note, not) {
					t.Errorf("note %q has %q", limit.Note, not)
				}
			}
		})
	}
}
