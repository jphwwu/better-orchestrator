package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// send hands text to the running turn as the core does, within its
// deadline.
func send(t *testing.T, steering *worker.Steering, text string, within time.Duration) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	return steering.Send(ctx, text)
}

// answers are the stop reasons the fake answered prompts with, in order.
func (f *fixture) answers() []string {
	f.t.Helper()
	var reasons []string
	for _, line := range f.rawEntries() {
		var entry struct {
			Answered   json.RawMessage `json:"answered"`
			StopReason string          `json:"stop_reason"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.Answered != nil {
			reasons = append(reasons, entry.StopReason)
		}
	}
	return reasons
}

// userMessages are the texts of the messages sent now the fake received.
func (f *fixture) sentNowPrompts() []string {
	prompts := f.prompts()
	if len(prompts) == 0 {
		return nil
	}
	return prompts[1:]
}

// The order of the two answers is assumed: either may come first.
func TestSendNowFoldsIntoTheRunningTurnAsOneRequestWithOneReplyAndTokensOnce(t *testing.T) {
	for _, tt := range []struct {
		name     string
		scenario []string
		answers  []string
	}{
		{"cancelled first", nil, []string{"cancelled", "end_turn"}},
		{"end_turn first", []string{copilottest.EndTurnFirst}, []string{"end_turn", "cancelled"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, tt.scenario...)
			session, d := f.openWorker(t)
			var seen observed
			steering := &worker.Steering{}

			run := seen.startRunning(t, f, session, d, copilottest.WaitTask, steering)
			if err := send(t, steering, "Also check the docs. "+copilottest.FinishMessage, 5*time.Second); err != nil {
				t.Fatalf("send now = %v", err)
			}
			run.wait(t, 5*time.Second)

			if run.err != nil || !strings.Contains(run.reply, "Waiting.") || !strings.Contains(run.reply, "Also: Also check the docs.") {
				t.Fatalf("request = %q, %v; want one reply that covers both", run.reply, run.err)
			}
			if answers := f.answers(); !slices.Equal(answers, tt.answers) {
				t.Fatalf("the fake answered %v, want %v", answers, tt.answers)
			}
			want := worker.TokenCounts{TotalTokens: 29700, InputTokens: 29200, CachedInputTokens: 28000, OutputTokens: 500, ReasoningOutputTokens: 200}
			var counted worker.TokenCounts
			final := false
			for _, usage := range seen.usage {
				counted = counted.Add(usage.Tokens)
				final = final || usage.Final
			}
			if counted != want || !final {
				t.Fatalf("usage = %+v, want the tokens once, final", seen.usage)
			}
			if !run.session.Reusable() {
				t.Error("the request ended its process")
			}
		})
	}
}

func TestTwoMessagesSentNowArriveInOrderEachConfirmedByItsOwnUserMessage(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	var seen observed
	steering := &worker.Steering{}

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, steering)
	for _, text := range []string{"First addition.", "Second addition. " + copilottest.FinishMessage} {
		if err := send(t, steering, text, 5*time.Second); err != nil {
			t.Fatalf("send now %q = %v", text, err)
		}
	}
	run.wait(t, 5*time.Second)

	if prompts := f.sentNowPrompts(); !slices.Equal(prompts, []string{"First addition.", "Second addition. " + copilottest.FinishMessage}) {
		t.Fatalf("messages sent now = %q, want each once, in order", prompts)
	}
	first, second := strings.Index(run.reply, "Also: First addition."), strings.Index(run.reply, "Also: Second addition.")
	if run.err != nil || first < 0 || second < first {
		t.Fatalf("reply = %q, %v", run.reply, run.err)
	}
}

func TestMessageCopilotTakesAfterTheTurnEndedRunsInTheSameRequestAndItsAnswerIsTheReply(t *testing.T) {
	f := newFixture(t, copilottest.TakeLate)
	session, d := f.openWorker(t)
	var seen observed
	steering := &worker.Steering{}

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, steering)
	if err := send(t, steering, "Second question.", 5*time.Second); err != nil {
		t.Fatalf("send now = %v", err)
	}
	run.wait(t, 5*time.Second)

	if run.err != nil || run.reply != "Answer: Second question." {
		t.Fatalf("request = %q, %v; want the answer to the message sent now as the reply", run.reply, run.err)
	}
	if answers := f.answers(); !slices.Equal(answers, []string{"end_turn", "end_turn"}) {
		t.Fatalf("answers = %v", answers)
	}
	if len(seen.usage) != 2 || seen.usage[0].Final || !seen.usage[1].Final {
		t.Fatalf("usage = %+v, want each turn's tokens once, the last final", seen.usage)
	}

	// Once Copilot answered every prompt, nothing reaches the request.
	if err := send(t, steering, "Too late.", time.Second); !errors.Is(err, worker.ErrNoRunningTurn) {
		t.Fatalf("send now after the request = %v, want no running turn", err)
	}
	if prompts := f.sentNowPrompts(); len(prompts) != 1 {
		t.Fatalf("prompts after the request = %q, want none written", prompts)
	}
}

func TestMessageWithoutUserMessageInTimeIsUnknownAndConfirmedLateOnceBeforeTheRequestEnds(t *testing.T) {
	f := newFixture(t, copilottest.LateUserMessage)
	session, d := f.openWorker(t)
	var seen observed
	steering := &worker.Steering{}
	var mu sync.Mutex
	var late []string
	steering.OnLateConfirmation(func(message worker.SteeringMessage) {
		mu.Lock()
		late = append(late, message.Text)
		mu.Unlock()
	})

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, steering)
	text := "Late addition. " + copilottest.FinishMessage
	if err := send(t, steering, text, 200*time.Millisecond); !errors.Is(err, worker.ErrDeliveryUnconfirmed) {
		t.Fatalf("send now = %v, want an unconfirmed message", err)
	}
	mu.Lock()
	early := len(late)
	mu.Unlock()
	if early != 0 {
		t.Fatalf("confirmed late before the user.message: %q", late)
	}
	run.wait(t, 5*time.Second)

	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(late, []string{text}) {
		t.Fatalf("late confirmations = %q, want the message once", late)
	}
	if prompts := f.sentNowPrompts(); len(prompts) != 1 {
		t.Fatalf("messages sent = %q, want it sent once", prompts)
	}
	if run.err != nil {
		t.Fatalf("request = %v", run.err)
	}
}

// Two receivers can send the same words. A late confirmation names which of
// their messages the turn took.
func TestLateConfirmationNamesTheMessageItConfirms(t *testing.T) {
	f := newFixture(t, copilottest.LateUserMessage)
	session, d := f.openWorker(t)
	var seen observed
	steering := &worker.Steering{}
	confirmed := make(chan worker.SteeringMessage, 4)
	steering.OnLateConfirmation(func(message worker.SteeringMessage) { confirmed <- message })

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, steering)
	sent := worker.SteeringMessage{Text: "Late addition. " + copilottest.FinishMessage, ID: 7}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := steering.SendMessage(ctx, sent); !errors.Is(err, worker.ErrDeliveryUnconfirmed) {
		t.Fatalf("send now = %v, want an unconfirmed message", err)
	}
	run.wait(t, 5*time.Second)

	select {
	case got := <-confirmed:
		if got != sent {
			t.Fatalf("late confirmation = %+v, want %+v", got, sent)
		}
	default:
		t.Fatal("no late confirmation")
	}
}

func TestProcessThatExitsAfterAMessageSentNowFailsTheRequest(t *testing.T) {
	for _, tt := range []struct {
		scenario string
		// confirmed says whether its user.message arrived first.
		confirmed bool
	}{{copilottest.ExitOnMessage, false}, {copilottest.ExitAfterMessage, true}} {
		t.Run(tt.scenario, func(t *testing.T) {
			f := newFixture(t, tt.scenario)
			session, d := f.openWorker(t)
			var seen observed
			steering := &worker.Steering{}

			run := seen.startRunning(t, f, session, d, copilottest.WaitTask, steering)
			began := time.Now()
			err := send(t, steering, "Also this.", 10*time.Second)
			if tt.confirmed && err != nil || !tt.confirmed && !errors.Is(err, worker.ErrDeliveryUnconfirmed) {
				t.Fatalf("send now = %v", err)
			}
			if elapsed := time.Since(began); elapsed > 3*time.Second {
				t.Errorf("send now waited %s for a process that had ended", elapsed)
			}
			run.wait(t, 5*time.Second)
			if run.err == nil || !strings.Contains(run.err.Error(), "ended during the request") {
				t.Fatalf("request = %v, want a failure saying the process ended", run.err)
			}
			if prompts := f.sentNowPrompts(); len(prompts) != 1 {
				t.Fatalf("messages sent = %q, want it sent once", prompts)
			}
		})
	}
}

func TestCancelWhileAMessageSentNowIsOpenEndsBothPromptsOnce(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	var seen observed
	steering := &worker.Steering{}

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, steering)
	if err := send(t, steering, "Pending addition.", 5*time.Second); err != nil {
		t.Fatalf("send now = %v", err)
	}
	run.cancel()
	run.wait(t, 3*time.Second)

	if run.err != nil {
		t.Fatalf("canceled request = %v", run.err)
	}
	if answers := f.answers(); !slices.Equal(answers, []string{"cancelled", "cancelled"}) {
		t.Fatalf("answers = %v, want both prompts canceled", answers)
	}
	if len(seen.usage) != 1 || seen.usage[0].Final {
		t.Fatalf("usage = %+v, want the tokens once, partial", seen.usage)
	}
	if err := send(t, steering, "After the cancel.", time.Second); !errors.Is(err, worker.ErrNoRunningTurn) {
		t.Fatalf("send now after the cancel = %v", err)
	}
}

// waitForMethod polls the fake's log until it received method.
func (f *fixture) waitForMethod(t *testing.T, method string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !slices.Contains(f.methods(), method) {
		if time.Now().After(deadline) {
			t.Fatalf("the fake received no %s within %s: %v", method, within, f.methods())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCancelBetweenRegisteringAndWritingAMessageSentNowWritesNoPromptAfterTheCancel(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	var seen observed
	steering := &worker.Steering{}

	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, steering)
	// The cancel goes out after the message was registered as open and
	// before its prompt is written.
	beforeSentNowWrite = func() {
		run.cancel()
		f.waitForMethod(t, "session/cancel", 3*time.Second)
	}
	t.Cleanup(func() { beforeSentNowWrite = nil })

	err := send(t, steering, "Raced addition.", 5*time.Second)
	run.wait(t, 3*time.Second)

	if !errors.Is(err, worker.ErrNoRunningTurn) {
		t.Fatalf("send now during the cancel = %v, want no running turn", err)
	}
	methods := f.methods()
	canceled := slices.Index(methods, "session/cancel")
	if slices.Contains(methods[canceled:], "session/prompt") {
		t.Fatalf("a session/prompt went out after session/cancel: %v", methods)
	}
	if run.err != nil {
		t.Fatalf("canceled request = %v", run.err)
	}
}
