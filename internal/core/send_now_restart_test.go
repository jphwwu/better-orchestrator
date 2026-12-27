package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// startNowService starts a writer on a service over stateDir whose runtime
// takes messages into the running turn through deliver, and returns how to
// stop that service.
func startNowService(t *testing.T, stateDir string, deliver func(context.Context, string) error) (*interruptFixture, func()) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	stopped := func() { stop(); service.WaitForShutdown() }
	t.Cleanup(stopped)
	backend := nowBackend{interruptBackend: newInterruptBackend(t, ""), deliver: deliver}
	service.backends.Register(worker.Codex, backend)
	f := &interruptFixture{T: t, Service: service, backend: backend.interruptBackend, owner: WorkerOwner{OwnerID: "owner"}}
	if f.receipt, err = service.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, WorkerOwner: f.owner, Task: "First task"}); err != nil {
		t.Fatal(err)
	}
	f.checkout = f.run().request.Checkout
	return f, stopped
}

// A message whose outcome the service never learned keeps its submission ID
// taken after a restart, so a retry of a lost answer does not send it twice.
func TestUnsettledSendNowSubmissionIDStaysUnknownAfterARestart(t *testing.T) {
	for _, test := range []struct {
		name string
		// deliver is the runtime's handling; it reports on entered.
		deliver func(entered chan<- struct{}) func(context.Context, string) error
		// stopDuring stops the service while the message is handed over.
		stopDuring bool
	}{
		{name: "runtime did not confirm", deliver: func(entered chan<- struct{}) func(context.Context, string) error {
			return func(context.Context, string) error {
				entered <- struct{}{}
				return worker.ErrDeliveryUnconfirmed
			}
		}},
		{name: "service stopped while the runtime confirmed", stopDuring: true,
			deliver: func(entered chan<- struct{}) func(context.Context, string) error {
				return func(ctx context.Context, _ string) error {
					entered <- struct{}{}
					<-ctx.Done()
					// A runtime that only waited for its answer says no more.
					return ctx.Err()
				}
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stateDir, entered := t.TempDir(), make(chan struct{}, 1)
			f, stop := startNowService(t, stateDir, test.deliver(entered))
			input := SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Change direction", Delivery: DeliveryNow,
				SubmissionID: "lost-answer", WorkerOwner: f.owner}
			answered := make(chan error, 1)
			go func() {
				_, err := f.Submit(input, Coordinator)
				answered <- err
			}()
			<-entered
			if test.stopDuring {
				stop()
			}
			if err := <-answered; !errors.Is(err, ErrSendNowUnknown) {
				t.Fatalf("send now = %v, want an unknown outcome", err)
			}
			stop()

			restarted := restartService(t, stateDir)
			for _, delivery := range []DeliveryMode{DeliveryNow, DeliveryQueue} {
				input.Delivery = delivery
				receipt, err := restarted.Submit(input, Coordinator)
				if !errors.Is(err, ErrSendNowUnknown) || !strings.Contains(err.Error(), "new submission ID") {
					t.Fatalf("retry with %s after the restart = %+v, %v; want the unknown outcome", delivery, receipt, err)
				}
			}
			if requests := restarted.Snapshot().Workers[0].RequestIDs; len(requests) != 1 {
				t.Fatalf("requests after the retries = %v, want only the first", requests)
			}
		})
	}
}

// A message the service knows was not sent leaves its submission ID free
// after a restart, as before it.
func TestRefusedSendNowSubmissionIDStaysFreeAfterARestart(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	f, stop := startNowService(t, stateDir, func(context.Context, string) error { return worker.ErrNoRunningTurn })
	if _, err := f.submitNow("Change direction", "refused"); !errors.Is(err, ErrSendNowRefused) {
		t.Fatalf("send now = %v, want a refusal", err)
	}
	stop()

	restarted := restartService(t, stateDir)
	restarted.mu.Lock()
	defer restarted.mu.Unlock()
	if len(restarted.unknownNow) != 0 {
		t.Fatalf("unknown submissions after the restart = %v, want none", restarted.unknownNow)
	}
}
