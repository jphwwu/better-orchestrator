package core

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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

	steering := f.lateSteering(f.receipt.RequestID)
	steering.ConfirmLate("A message nobody sent.")
	steering.ConfirmLate("Late please.")
	steering.ConfirmLate("Late please.")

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
	steering.ConfirmLate("Late please.")
	if after := f.status(f.receipt.RequestID); !reflect.DeepEqual(after.SentNow, done.SentNow) {
		t.Fatalf("a confirmation after the request ended changed it: %+v", after.SentNow)
	}
}
