package core

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// lateSteering is the steering of the request, through which the fixture's
// runtime reports a late confirmation.
func (f *interruptFixture) lateSteering(requestID string) *worker.Steering {
	f.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[requestID].steering
}

// A message the runtime confirms after Send now answered unknown is recorded
// once, marked confirmed late, while the request runs; a retry with its
// submission ID then returns the receipt instead of sending it again.
func TestSendNowThatTheRuntimeConfirmsLateIsRecordedOnceBeforeTheReply(t *testing.T) {
	previous := sendNowTimeout
	sendNowTimeout = 200 * time.Millisecond
	t.Cleanup(func() { sendNowTimeout = previous })
	sent := make(chan string, 8)
	f, _ := startNowFixtureWith(t, "", func(ctx context.Context, text string) error {
		sent <- text
		<-ctx.Done()
		return fmt.Errorf("%w: no confirmation in time", worker.ErrDeliveryUnconfirmed)
	})

	_, err := f.submitNow("Late please.", "now-late")
	if !errors.Is(err, ErrSendNowUnknown) || !strings.Contains(err.Error(), "confirmed_late") {
		t.Fatalf("send now = %v, want an unknown outcome that says a late confirmation may still appear", err)
	}
	if status := f.status(f.receipt.RequestID); len(status.SentNow) != 0 {
		t.Fatalf("recorded before the runtime confirmed it: %+v", status.SentNow)
	}
	if _, err := f.submitNow("Late please.", "now-late"); !errors.Is(err, ErrSendNowUnknown) {
		t.Fatalf("retry before the late confirmation = %v, want unknown outcome", err)
	}

	steering := f.lateSteering(f.receipt.RequestID)
	steering.ConfirmLate(worker.SteeringMessage{Text: "A message nobody sent."})
	steering.ConfirmLate(worker.SteeringMessage{Text: "Late please."})
	steering.ConfirmLate(worker.SteeringMessage{Text: "Late please."})

	status := f.status(f.receipt.RequestID)
	if len(status.SentNow) != 1 || status.SentNow[0].Text != "Late please." || !status.SentNow[0].ConfirmedLate ||
		status.SentNow[0].SubmissionID != "now-late" || status.SentNow[0].Sender != Coordinator {
		t.Fatalf("sent_now = %+v, want the message once, confirmed late", status.SentNow)
	}
	steps := 0
	for _, group := range status.ToolGroups {
		if group.Kind == sentNowKind {
			steps++
			if group.Call != "Late please." || !strings.Contains(group.Output, "confirmed it late") {
				t.Errorf("step = %+v", group)
			}
		}
	}
	if steps != 1 {
		t.Fatalf("steps = %+v, want one message sent now", status.ToolGroups)
	}

	receipt, err := f.submitNow("Late please.", "now-late")
	if err != nil || receipt.RequestID != f.receipt.RequestID || !receipt.SentIntoRunningRequest {
		t.Fatalf("retry = %+v, %v; want the receipt of the late message", receipt, err)
	}
	if len(sent) != 1 {
		t.Fatalf("the runtime got the message %d times", len(sent))
	}

	f.backend.replies <- "Done"
	done := f.wait(f.receipt.RequestID)
	if done.Status != completed || len(done.SentNow) != 1 {
		t.Fatalf("request = %s, sent_now %+v", done.Status, done.SentNow)
	}
	steering.ConfirmLate(worker.SteeringMessage{Text: "Late please."})
	if after := f.status(f.receipt.RequestID); !reflect.DeepEqual(after.SentNow, done.SentNow) {
		t.Fatalf("a confirmation after the request ended changed it: %+v", after.SentNow)
	}
}

func TestUnknownSendNowSubmissionIDBlocksRetries(t *testing.T) {
	previous := sendNowTimeout
	sendNowTimeout = 20 * time.Millisecond
	t.Cleanup(func() { sendNowTimeout = previous })
	for _, test := range []struct {
		name         string
		run, timeout bool
	}{
		{name: "single worker timeout", timeout: true},
		{name: "single worker unconfirmed"},
		{name: "run timeout", run: true, timeout: true},
		{name: "run unconfirmed", run: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sent := make(chan string, 8)
			f, _ := startNowFixtureWith(t, "", func(ctx context.Context, task string) error {
				sent <- task
				if test.timeout {
					<-ctx.Done()
					return ctx.Err()
				}
				return worker.ErrDeliveryUnconfirmed
			})
			label := "test run"
			f.mu.Lock()
			f.workers[0].worker.RunLabel = label
			f.mu.Unlock()
			input := SubmitInput{Task: "Change direction", SubmissionID: "unknown", Delivery: DeliveryNow, WorkerOwner: f.owner}
			submitUnknown := func() {
				t.Helper()
				if test.run {
					input.RunLabel = label
					result, err := f.SubmitRun(t.Context(), input, false)
					if err != nil || len(result.Entries) != 1 || result.Entries[0].Receipt != nil ||
						!strings.Contains(result.Entries[0].Error, ErrSendNowUnknown.Error()) {
						t.Errorf("run submit = %+v, %v, want unknown outcome", result, err)
					} else if !strings.Contains(result.Entries[0].Error, "new submission ID") {
						t.Errorf("unknown outcome should say how to send again: %s", result.Entries[0].Error)
					}
					return
				}
				input.WorkerID = f.receipt.WorkerID
				if receipt, err := f.Submit(input, Coordinator); !errors.Is(err, ErrSendNowUnknown) {
					t.Errorf("submit = %+v, %v, want unknown outcome", receipt, err)
				} else if !strings.Contains(err.Error(), "new submission ID") {
					t.Errorf("unknown outcome should say how to send again: %s", err)
				}
			}

			submitUnknown()
			submitUnknown()
			input.Delivery = DeliveryQueue
			submitUnknown()
			f.backend.replies <- "Done"
			f.wait(f.receipt.RequestID)
			input.Delivery = DeliveryNow
			submitUnknown()
			input.Delivery = DeliveryInterrupt
			submitUnknown()

			other := SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Another task", SubmissionID: input.SubmissionID, WorkerOwner: f.owner}
			if !test.run {
				if _, err := f.Submit(other, Coordinator); err == nil || errors.Is(err, ErrSendNowUnknown) {
					t.Errorf("another task under the same ID = %v, want a refusal that does not claim it was sent", err)
				}
			}

			if len(sent) != 1 {
				t.Errorf("runtime received %d messages, want one", len(sent))
			}
			if workers := f.List().Workers; len(workers) != 1 || len(workers[0].RequestIDs) != 1 {
				t.Errorf("retry created another request: %+v", workers)
			}
		})
	}
}

func TestLateSendNowConfirmationsBelongToTheRequestOnlyUntilItIsStopped(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"cancel", "interrupt"} {
		t.Run(action, func(t *testing.T) {
			finishCancel := make(chan struct{})
			backend := newInterruptBackend(t, "")
			backend.finishCancel = finishCancel
			f, _ := startNowFixtureWithBackend(t, "", nowBackend{
				interruptBackend: backend,
				deliver:          func(context.Context, string) error { return worker.ErrDeliveryUnconfirmed },
			})
			const before, after = "Before stop.", "After stop."
			expectUnknown := func(text, id string) {
				t.Helper()
				if _, err := f.submitNow(text, id); !errors.Is(err, ErrSendNowUnknown) {
					t.Fatalf("submit %q = %v, want unknown outcome", id, err)
				}
			}
			expectUnknown(before, "before")
			expectUnknown(after, "after")
			steering := f.lateSteering(f.receipt.RequestID)
			steering.ConfirmLate(worker.SteeringMessage{Text: before})
			var follow Receipt
			if action == "interrupt" {
				follow = f.submit("Stop and continue.", DeliveryInterrupt)
			} else if _, err := f.Cancel(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
				t.Fatal(err)
			}
			steering.ConfirmLate(worker.SteeringMessage{Text: after})

			if stopping := f.status(f.receipt.RequestID); stopping.Status != canceling ||
				len(stopping.SentNow) != 1 || stopping.SentNow[0].SubmissionID != "before" || !stopping.SentNow[0].ConfirmedLate {
				t.Fatalf("stopping request = %s, sent_now %+v, want only the confirmation before the %s", stopping.Status, stopping.SentNow, action)
			}
			expectUnknown(after, "after")
			if receipt, err := f.submitNow(before, "before"); err != nil || receipt.RequestID != f.receipt.RequestID || !receipt.SentIntoRunningRequest {
				t.Fatalf("retry of confirmed message = %+v, %v", receipt, err)
			}
			close(finishCancel)
			if stopped := f.wait(f.receipt.RequestID); stopped.Status != canceled || len(stopped.SentNow) != 1 {
				t.Fatalf("stopped request = %s, sent_now %+v", stopped.Status, stopped.SentNow)
			}
			if action == "interrupt" {
				next := f.run()
				if !strings.Contains(next.request.Task, before) || strings.Contains(next.request.Task, after) {
					t.Fatalf("interrupting task = %q, want only the first message carried", next.request.Task)
				}
				f.backend.replies <- "Done."
				f.wait(follow.RequestID)
			}
		})
	}
}

func TestLateSendNowConfirmsTheIdentifiedSubmissionWhenTextsMatch(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		onTimeFirst bool
		textOnly    bool
		echoes      []int
		want        []string
	}{
		{name: "first on time", onTimeFirst: true, echoes: []int{1, 1}, want: []string{"first", "second"}},
		{name: "in reverse order", echoes: []int{1, 1, 0}, want: []string{"second", "first"}},
		{name: "only second", echoes: []int{1, 1}, want: []string{"second"}},
		{name: "oldest match for text only", textOnly: true, echoes: []int{1}, want: []string{"first"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			const text = "Use the second approach."
			ids := []string{"first", "second"}
			var delivered []worker.SteeringMessage
			f, _ := startNowFixtureWithBackend(t, "", nowBackend{
				interruptBackend: newInterruptBackend(t, ""),
				deliverMessage: func(_ context.Context, message worker.SteeringMessage) error {
					delivered = append(delivered, message)
					if test.onTimeFirst && len(delivered) == 1 {
						return nil
					}
					return worker.ErrDeliveryUnconfirmed
				},
			})
			for i, submissionID := range ids {
				receipt, err := f.submitNow(text, submissionID)
				if test.onTimeFirst && i == 0 {
					if err != nil || !receipt.SentIntoRunningRequest {
						t.Fatalf("first submit = %+v, %v, want the on-time receipt", receipt, err)
					}
				} else if !errors.Is(err, ErrSendNowUnknown) {
					t.Fatalf("submit %q = %v, want unknown outcome", submissionID, err)
				}
			}
			if len(delivered) != len(ids) {
				t.Fatalf("runtime received %+v, want two messages", delivered)
			}

			steering := f.lateSteering(f.receipt.RequestID)
			for _, i := range test.echoes {
				echo := delivered[i]
				if test.textOnly {
					echo.ID = 0
				}
				steering.ConfirmLate(echo)
			}
			status := f.status(f.receipt.RequestID)
			var got []string
			for _, message := range status.SentNow {
				got = append(got, message.SubmissionID)
				wantLate := !(test.onTimeFirst && message.SubmissionID == "first")
				if message.ConfirmedLate != wantLate {
					t.Errorf("confirmed_late of %q = %t, want %t", message.SubmissionID, message.ConfirmedLate, wantLate)
				}
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("identical messages recorded for %v, want %v", got, test.want)
			}
			for _, submissionID := range ids {
				receipt, err := f.submitNow(text, submissionID)
				if slices.Contains(test.want, submissionID) {
					if err != nil || receipt.RequestID != f.receipt.RequestID || !receipt.SentIntoRunningRequest {
						t.Errorf("retry %q = %+v, %v, want its receipt", submissionID, receipt, err)
					}
				} else if !errors.Is(err, ErrSendNowUnknown) {
					t.Errorf("retry %q = %+v, %v, want unknown outcome", submissionID, receipt, err)
				}
			}
			if len(delivered) != len(ids) {
				t.Fatalf("retry wrote to the runtime again: %+v", delivered)
			}
		})
	}
}

func TestLateSendNowAdoptsAWorkerWithoutAConversation(t *testing.T) {
	t.Parallel()
	var message worker.SteeringMessage
	f, _ := startNowFixtureWithBackend(t, "", nowBackend{
		interruptBackend: newInterruptBackend(t, ""),
		deliverMessage: func(_ context.Context, sent worker.SteeringMessage) error {
			message = sent
			return worker.ErrDeliveryUnconfirmed
		},
	})
	f.mu.Lock()
	f.workers[0].worker.WorkerOwner = WorkerOwner{}
	steering := f.workers[0].active.steering
	f.mu.Unlock()

	if _, err := f.submitNow("Change direction", "late"); !errors.Is(err, ErrSendNowUnknown) {
		t.Fatalf("submit = %v, want unknown outcome", err)
	}
	if owner := storedOwner(f.Service); owner != "" {
		t.Fatalf("owner = %q before the confirmation", owner)
	}
	steering.ConfirmLate(message)
	if owner := storedOwner(f.Service); owner != f.owner.OwnerID {
		t.Errorf("owner = %q after the late confirmation, want %q", owner, f.owner.OwnerID)
	}
	f.backend.replies <- "Done."
	f.wait(f.receipt.RequestID)
}

// A runtime that answers "no running turn" only after the deadline has
// refused the message all the same: the outcome is not unknown, and a retry
// with the submission ID sends it again instead of replaying an unknown one.
func TestSendNowRefusedByTheRuntimeAfterTheDeadlineIsARefusal(t *testing.T) {
	previous := sendNowTimeout
	sendNowTimeout = 100 * time.Millisecond
	t.Cleanup(func() { sendNowTimeout = previous })
	calls := make(chan string, 8)
	f, _ := startNowFixtureWith(t, "", func(ctx context.Context, text string) error {
		calls <- text
		<-ctx.Done()
		return worker.NoRunningTurn("the turn ended")
	})

	_, err := f.submitNow("Late turn.", "now-no-turn")
	if !errors.Is(err, ErrSendNowRefused) || errors.Is(err, ErrSendNowUnknown) || !strings.Contains(err.Error(), "the turn ended") {
		t.Fatalf("send now = %v, want a refusal that names the runtime's reason", err)
	}
	if _, err := f.submitNow("Late turn.", "now-no-turn"); !errors.Is(err, ErrSendNowRefused) {
		t.Fatalf("retry = %v, want the runtime asked again and refusing again", err)
	}
	if len(calls) != 2 {
		t.Fatalf("the runtime got the message %d times, want 2 (no unknown outcome held the retry)", len(calls))
	}
	if status := f.status(f.receipt.RequestID); len(status.SentNow) != 0 {
		t.Fatalf("a refused message was recorded: %+v", status.SentNow)
	}
}
