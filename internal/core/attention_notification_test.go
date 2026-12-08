package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWaitingWorkerAnnouncesEachPendingItemOnce(t *testing.T) {
	backend := &attentionTestBackend{asked: make(chan struct{}), answered: make(chan struct{}, 2)}
	service := newAttentionTestService(t, backend)
	events := make(chan WorkerAttention, 3)
	service.SetWorkerAttentionNotifier(func(event WorkerAttention) { events <- event })

	receipt, err := service.Start(StartInput{
		Repository: initStartupTestRepository(t),
		Name:       "Publisher", Task: "Publish the changes.",
		WorkerOwner: WorkerOwner{OwnerID: "release", OwnerLabel: "Release planning"},
	})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-backend.asked:
	case <-time.After(10 * time.Second):
		status, err := service.Status(receipt.RequestID)
		t.Fatalf("worker never asked the user: %+v, %v", status, err)
	}

	seen := map[AttentionKind]bool{}
	for range 2 {
		select {
		case event := <-events:
			if event.WorkerID != receipt.WorkerID || event.WorkerName != "Publisher" || event.OwnerLabel != "Release planning" {
				t.Fatalf("unexpected notification details: %+v", event)
			}
			seen[event.Kind] = true
		case <-time.After(3 * time.Second):
			t.Fatal("missing attention notification")
		}
	}
	if !seen[AttentionApproval] || !seen[AttentionQuestion] {
		t.Fatalf("notifications = %v, want an approval and a question", seen)
	}

	status, err := service.Status(receipt.RequestID)
	if err != nil || len(status.Approvals) != 1 || len(status.Questions) != 1 {
		t.Fatalf("pending items = %+v, %v", status, err)
	}
	for range 3 {
		service.Snapshot()
	}

	// Copy the journal as it would look if the service stopped abruptly.
	checkAttentionRecovery(t, service.stateDir, receipt.RequestID)

	if err := service.DecideApproval(status.Approvals[0].ID, DecisionDeny); err != nil {
		t.Fatal(err)
	}
	if err := service.AnswerQuestion(status.Questions[0].ID, worker.QuestionAnswers{"format": {"Markdown"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	select {
	case extra := <-events:
		t.Fatalf("unexpected repeated notification: %+v", extra)
	default:
	}
}

func checkAttentionRecovery(t *testing.T, journal, requestID string) {
	t.Helper()
	record := requestID + ".json"
	data, err := os.ReadFile(filepath.Join(journal, record))
	if err != nil {
		t.Fatal(err)
	}
	recoveredJournal := t.TempDir()
	if err := os.WriteFile(filepath.Join(recoveredJournal, record), data, 0600); err != nil {
		t.Fatal(err)
	}

	restarted := restartService(t, recoveredJournal)
	status, err := restarted.Status(requestID)
	if err != nil || len(status.Approvals) != 1 || status.Approvals[0].State != "expired" ||
		len(status.Questions) != 1 || status.Questions[0].State != "expired" {
		t.Fatalf("recovered attention items = %+v, %v; want expired", status, err)
	}
}

func TestWaitingWorkerOnlyNotifiesWithoutAnOpenConversation(t *testing.T) {
	for _, test := range []struct {
		name        string
		stopViewing bool
	}{
		{name: "another viewer still shows this worker"},
		{name: "the last viewer has left", stopViewing: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := &attentionTestBackend{ask: make(chan struct{}), asked: make(chan struct{}), answered: make(chan struct{}, 2)}
			service := newAttentionTestService(t, backend)
			notified := make(chan WorkerAttention, 2)
			service.SetWorkerAttentionNotifier(func(event WorkerAttention) { notified <- event })

			receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Task: "Publish the changes."})
			if err != nil {
				t.Fatal(err)
			}
			closeFirst, err := service.WatchWorkerConversation(receipt.WorkerID)
			if err != nil {
				t.Fatal(err)
			}
			closeSecond, err := service.WatchWorkerConversation(receipt.WorkerID)
			if err != nil {
				t.Fatal(err)
			}
			defer closeSecond()
			closeFirst()
			if test.stopViewing {
				closeSecond()
			}

			close(backend.ask)
			select {
			case <-backend.asked:
			case <-time.After(10 * time.Second):
				t.Fatal("worker never asked the user")
			}

			if test.stopViewing {
				select {
				case <-notified:
				case <-time.After(3 * time.Second):
					t.Fatal("a worker without a viewer should notify")
				}
			} else {
				select {
				case event := <-notified:
					t.Fatalf("the open conversation should suppress %+v", event)
				case <-time.After(50 * time.Millisecond):
				}
			}
		})
	}
}

func newAttentionTestService(t *testing.T, backend *attentionTestBackend) *Service {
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

type attentionTestBackend struct {
	shutdownBackend
	ask      chan struct{}
	asked    chan struct{}
	answered chan struct{}
}

func (b *attentionTestBackend) Run(_ worker.Session, request worker.Request) (worker.Session, string, error) {
	if b.ask != nil {
		select {
		case <-b.ask:
		case <-request.Service.Done():
			return nil, "", worker.MarkInterrupted(request, request.Service.Err())
		}
	}

	for range 2 {
		request.Approvals.Pending("approval", runtime.Operation{Command: "private command"}, func(runtime.Decision) error {
			b.answered <- struct{}{}
			return nil
		})
		request.Questions.Pending("question", []worker.QuestionPrompt{{ID: "format", Question: "private question", IsOther: true}},
			func(worker.QuestionAnswers) error {
				b.answered <- struct{}{}
				return nil
			}, nil)
	}
	close(b.asked)

	for range 2 {
		select {
		case <-b.answered:
		case <-request.Service.Done():
			return nil, "", worker.MarkInterrupted(request, request.Service.Err())
		}
	}

	return nil, "Done.", nil
}

func TestConnectedTUIReceivesAttentionInsteadOfTheDesktop(t *testing.T) {
	backend := &attentionTestBackend{ask: make(chan struct{}), asked: make(chan struct{}), answered: make(chan struct{}, 2)}
	service := newAttentionTestService(t, backend)
	notified := make(chan WorkerAttention, 4)
	service.SetWorkerAttentionNotifier(func(event WorkerAttention) { notified <- event })

	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Name: "Publisher", Task: "Publish the changes."})
	if err != nil {
		t.Fatal(err)
	}
	events, stopWatching := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
	defer stopWatching()

	close(backend.ask)
	for range 2 {
		select {
		case notice := <-events:
			if notice.WorkerID != receipt.WorkerID || notice.WorkerName != "Publisher" || !notice.Notify {
				t.Fatalf("the TUI got the wrong notice: %+v", notice)
			}
			if !service.ClaimAttention(notice.ID) {
				t.Fatalf("the TUI could not claim %+v", notice)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the connected TUI never heard of the waiting worker")
		}
		select {
		case event := <-notified:
			if !event.ShownByTUI {
				t.Fatalf("the desktop notifier would show a second notice for %+v", event)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("the service stopped telling its sounds about the waiting worker")
		}
	}
}

func TestTUIGetsAttentionWhenTheServiceHasNoDesktopAlerts(t *testing.T) {
	backend := &attentionTestBackend{asked: make(chan struct{}), answered: make(chan struct{}, 2)}
	service := newAttentionTestService(t, backend)
	events, stopWatching := service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
	defer stopWatching()

	if _, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Task: "Publish the changes."}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
	case <-time.After(10 * time.Second):
		t.Fatal("a service without desktop alerts kept the event from the TUI")
	}
}
