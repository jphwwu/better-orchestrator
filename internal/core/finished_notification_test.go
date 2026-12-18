package core

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A request that ends while no TUI shows its worker announces itself once, so
// that the service can play the finished sound without a TUI in view.
func TestFinishedRequestAnnouncesOnceWithoutAnOpenConversation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		viewing bool
		outcome error
		want    string
	}{
		{name: "a completed request", want: completed},
		{name: "a failed request", outcome: errors.New("the provider rejected the request"), want: failed},
		{name: "a completed request a TUI shows", viewing: true, want: completed},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &finishedTestBackend{release: make(chan struct{}), outcome: test.outcome}
			service := newFinishedTestService(t, backend)
			announced := make(chan WorkerFinished, 2)
			service.SetWorkerFinishedNotifier(func(event WorkerFinished) { announced <- event })

			receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Task: "Publish the changes."})
			if err != nil {
				t.Fatal(err)
			}
			if test.viewing {
				release, err := service.WatchWorkerConversation(receipt.WorkerID)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			close(backend.release)

			if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
				t.Fatal(err)
			}

			if test.viewing {
				select {
				case event := <-announced:
					t.Fatalf("the open conversation should suppress %+v", event)
				case <-time.After(50 * time.Millisecond):
				}
				return
			}

			select {
			case event := <-announced:
				if event.WorkerID != receipt.WorkerID || event.RequestID != receipt.RequestID || event.Status != test.want {
					t.Fatalf("announced %+v, want worker %s, request %s and status %s", event, receipt.WorkerID, receipt.RequestID, test.want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("a finished request should announce itself")
			}

			select {
			case extra := <-announced:
				t.Fatalf("unexpected repeated announcement: %+v", extra)
			case <-time.After(50 * time.Millisecond):
			}
		})
	}
}

func newFinishedTestService(t *testing.T, backend *finishedTestBackend) *Service {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.backends.Register(worker.Codex, backend)
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})

	return service
}

// finishedTestBackend holds its request until the test releases it, so that a
// viewer can register before the request ends.
type finishedTestBackend struct {
	shutdownBackend
	release chan struct{}
	outcome error
}

func (b *finishedTestBackend) Run(_ worker.Session, request worker.Request) (worker.Session, string, error) {
	select {
	case <-b.release:
	case <-request.Service.Done():
		return nil, "", worker.MarkInterrupted(request, request.Service.Err())
	}

	return nil, "Done.", b.outcome
}

func TestReviewersAndVerifierFinishSilently(t *testing.T) {
	t.Parallel()
	f := startCorrectionWithOptions(t, ReviewerOptions{
		Reviewers:      []ReviewerSpec{{Runtime: RuntimeOpenCode}, {Runtime: RuntimeCodex}},
		VerifyFindings: profilePointer(true),
	})
	announced := make(chan WorkerFinished, 3)
	f.Service.SetWorkerFinishedNotifier(func(event WorkerFinished) { announced <- event })

	f.turn(f.writer)
	f.reviewer.reply <- actionableVerdict
	f.wait(f.original.Review.ReviewerRequestID)
	f.writer.reply <- `{"verdict":"clean"}`
	panel := f.wait(f.original.Review.Reviewers[1].RequestID)
	f.turn(f.reviewer)
	f.reviewer.reply <- singleDecision(panel.Review.Findings[0].ID, "refuted")
	f.wait(panel.Review.Verification.RequestID)

	select {
	case event := <-announced:
		t.Fatalf("review worker announced its completion: %+v", event)
	case <-time.After(100 * time.Millisecond):
	}
}
