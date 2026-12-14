package core

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func waitForCopilotQuestion(t *testing.T, service *Service, id string) RequestStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	status, err := service.WaitRequests(ctx, []string{id}, "", true, WaitOptions{})
	if err != nil || !status.AwaitingAnswer || len(status.Questions) != 1 || status.Questions[0].State != "pending" || status.AckID == "" {
		t.Fatalf("wait for Copilot question = %+v, %v", status, err)
	}
	return status
}

func TestCopilotQuestionWakesWaitsAndAcceptsOnlyTheFirstAnswer(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.QuestionTask)
	first := waitForCopilotQuestion(t, f.service, receipt.RequestID)
	repeat := waitForCopilotQuestion(t, f.service, receipt.RequestID)
	question := first.Questions[0]
	if repeat.AckID != first.AckID || repeat.Questions[0].ID != question.ID {
		t.Fatalf("repeat wait = %s/%s, want %s/%s", repeat.AckID, repeat.Questions[0].ID, first.AckID, question.ID)
	}

	// A client that ignores question events still sees a working request.
	// The same pending question is available to the TUI in its snapshot.
	snapshot := f.service.Snapshot().Requests[receipt.RequestID]
	if snapshot.Status != working || len(snapshot.Questions) != 1 || snapshot.Questions[0].ID != question.ID || len(snapshot.Approvals) != 0 {
		t.Fatalf("TUI request = %+v", snapshot)
	}
	ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	_, legacyErr := f.service.WaitRequests(ctx, []string{receipt.RequestID}, "", true, WaitOptions{IgnoreQuestions: true})
	stop()
	if !errors.Is(legacyErr, context.DeadlineExceeded) {
		t.Fatalf("wait without question events = %v; want it to keep waiting", legacyErr)
	}
	ctx, stop = context.WithTimeout(t.Context(), 100*time.Millisecond)
	_, ackErr := f.service.WaitRequests(ctx, []string{receipt.RequestID}, "", true, WaitOptions{Ack: first.AckID})
	stop()
	if !errors.Is(ackErr, context.DeadlineExceeded) {
		t.Fatalf("wait after confirming the question = %v; want it to keep waiting", ackErr)
	}

	start := make(chan struct{})
	var group sync.WaitGroup
	var tuiErr, coordinatorErr error
	group.Go(func() {
		<-start
		tuiErr = f.service.AnswerQuestion(question.ID, worker.QuestionAnswers{"branch": {"main"}})
	})
	group.Go(func() {
		<-start
		coordinatorErr = f.service.AnswerSessionQuestion(AnswerQuestionInput{
			RequestID: receipt.RequestID, QuestionID: question.ID, Answers: worker.QuestionAnswers{"branch": {"dev"}},
		}, "Coordinator")
	})
	close(start)
	group.Wait()
	if (tuiErr == nil) == (coordinatorErr == nil) || !strings.Contains(errors.Join(tuiErr, coordinatorErr).Error(), "already answered") {
		t.Fatalf("answers from TUI and coordinator = %v, %v", tuiErr, coordinatorErr)
	}
	done := f.wait(t, receipt.RequestID)
	if done.Status != completed || done.Reply != "Continuing after the form." {
		t.Fatalf("answer did not resume the turn: %s %q (%s)", done.Status, done.Reply, done.Error)
	}

	want := `"content":{"branch":"main"}`
	if coordinatorErr == nil {
		want = `"content":{"branch":"dev"}`
	}
	data, err := os.ReadFile(f.log)
	if err != nil || strings.Count(string(data), `"action":"accept"`) != 1 || !strings.Contains(string(data), want) {
		t.Fatalf("fake CLI did not receive exactly the winning answer: %v", err)
	}
}

func TestCopilotQuestionExpiresWhenItsTurnEnds(t *testing.T) {
	for _, action := range []string{"cancel", "close", "process exit", "service restart"} {
		t.Run(action, func(t *testing.T) {
			f := newCopilotFixture(t)
			receipt := f.start(t, "gpt-6.2-sol", copilottest.QuestionTask)
			wait := waitForCopilotQuestion(t, f.service, receipt.RequestID)
			question := wait.Questions[0]
			service := f.service
			var want string
			switch action {
			case "cancel":
				if _, err := service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
					t.Fatal(err)
				}
				want = canceled
			case "close":
				if err := service.CloseWorker(t.Context(), receipt.WorkerID); err != nil {
					t.Fatal(err)
				}
				want = canceled
			case "process exit":
				f.endIdleProcess(t, receipt.WorkerID)
				want = failed
			case "service restart":
				f.stop()
				service.WaitForShutdown()
				service = f.open(t)
				want = interrupted
			}
			ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
			defer stop()
			status, err := service.WaitStatus(ctx, receipt.RequestID)
			if err != nil || status.Status != want || len(status.Questions) != 1 || status.Questions[0].State != "expired" {
				t.Fatalf("request after %s = %+v, %v; want %s with an expired question", action, status, err, want)
			}
			answer := AnswerQuestionInput{RequestID: receipt.RequestID, QuestionID: question.ID, Answers: worker.QuestionAnswers{"branch": {"main"}}}
			if err := service.AnswerSessionQuestion(answer, "Coordinator"); err == nil || !strings.Contains(err.Error(), "the request ended ("+want+") before an answer") {
				t.Fatalf("answer after %s = %v", action, err)
			}
			if want == canceled {
				data, err := os.ReadFile(f.log)
				form := strings.Index(string(data), `"action":"cancel"`)
				stop := strings.Index(string(data), `"method":"session/cancel"`)
				if err != nil || form < 0 || stop < form {
					t.Fatalf("form was not canceled before the turn: %v", err)
				}
			}
		})
	}
}

func TestCopilotPermissionDoesNotCreateATUIApproval(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.AskTwiceTask)
	done := f.wait(t, receipt.RequestID)
	if done.Status != completed || len(done.Approvals) != 0 || !strings.Contains(done.Reply, "rm -rf build") {
		t.Fatalf("permission pattern = %s, %q, approvals %+v (%s)", done.Status, done.Reply, done.Approvals, done.Error)
	}
}
