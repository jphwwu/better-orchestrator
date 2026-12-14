package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func questionService(t *testing.T, owner WorkerOwner) (*Service, *workerRun, *requestRun) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	request := &requestRun{request: Request{Receipt: Receipt{RequestID: "request_one", WorkerID: "worker_one"}, Status: working},
		cancelContext: ctx, cancel: cancel, done: make(chan struct{})}
	run := &workerRun{worker: Worker{ID: "worker_one", WorkerOwner: owner, Role: readOnly, RequestIDs: []string{"request_one"}}, active: request}
	service := &Service{context: ctx, requestState: requestState{stateDir: t.TempDir(), workers: []*workerRun{run},
		requests: map[string]*requestRun{"request_one": request}}, pendingQuestions: make(map[string]pendingQuestion)}
	return service, run, request
}

func TestCoordinatorQuestionTextSurvivesCompaction(t *testing.T) {
	service, run, request := questionService(t, WorkerOwner{})
	prompts := []worker.QuestionPrompt{
		{ID: "format", Question: "Which output?\n" + strings.Repeat("ä", 25_000)},
		{ID: "audience", Question: "For whom?"},
	}
	service.questionObserver(run, request).Pending("server", prompts, func(worker.QuestionAnswers) error { return nil }, nil)

	list := service.List().Workers[0]
	if got := list.PendingQuestion; !strings.HasPrefix(got, "Which output? ") || !strings.HasSuffix(got, "(+1 more)") ||
		strings.Contains(got, "\n") || utf8.RuneCountInString(got) > 120 {
		t.Fatalf("question summary = %q", got)
	}
	status, _ := service.Status("request_one")
	result := status.CoordinatorResult(false)
	if len(result.Questions) != 1 || !result.DetailsOmitted || result.metadataSize() >= 20_000 ||
		!strings.Contains(result.Questions[0].Prompts[0].Question, "characters omitted") {
		t.Fatalf("compact result: %d bytes, %d questions, omitted %t", result.metadataSize(), len(result.Questions), result.DetailsOmitted)
	}
	if status.Questions[0].Prompts[0].Question != prompts[0].Question {
		t.Fatal("compaction changed the full question")
	}
}

func TestCoordinatorQuestionListsTheValueOfEveryChoice(t *testing.T) {
	status := RequestStatus{Request: Request{Questions: []Question{{
		State: "pending", Prompts: []worker.QuestionPrompt{{ID: "format", Options: options("Markdown")}},
	}}}}
	choice := status.CoordinatorResult(false).Questions[0].Prompts[0].Options[0]
	if choice.Value == nil || *choice.Value != "Markdown" || choice.Label != "Markdown" {
		t.Fatalf("choice = %+v, want explicit label and value", choice)
	}
}

func TestAnswerWithSeveralPendingQuestionsAndRequiredPrompts(t *testing.T) {
	service, run, request := questionService(t, WorkerOwner{})
	observer := service.questionObserver(run, request)
	var sent worker.QuestionAnswers
	respond := func(answers worker.QuestionAnswers) error {
		sent = answers
		return nil
	}
	observer.Pending("database", []worker.QuestionPrompt{
		{ID: "format", Header: "Format", Options: options("Plain", "Markdown")},
		{ID: "number", Header: "Copies", Kind: worker.AnswerInteger},
	}, respond, nil)
	observer.Pending("location", []worker.QuestionPrompt{{ID: "text", Question: "Where?"}}, respond, nil)

	first, second := request.request.Questions[0].ID, request.request.Questions[1].ID
	text := "Markdown"
	input := AnswerQuestionInput{RequestID: "request_one", Text: &text}
	if err := service.AnswerOwnedQuestion(input, WorkerOwner{}); err == nil ||
		!strings.Contains(err.Error(), first) || !strings.Contains(err.Error(), second) {
		t.Fatalf("ambiguous request = %v; want both IDs", err)
	}

	input.QuestionID = first
	if err := service.AnswerOwnedQuestion(input, WorkerOwner{}); !errors.Is(err, worker.ErrInvalidAnswer) {
		t.Fatalf("single text for two prompts = %v", err)
	}

	input.Text = nil
	input.Answers = worker.QuestionAnswers{"format": {"Markdown"}}
	if err := service.AnswerOwnedQuestion(input, WorkerOwner{}); err == nil || !strings.Contains(err.Error(), "answer each prompt") {
		t.Fatalf("omitted required answer = %v", err)
	}
	input.Answers["number"] = worker.QuestionAnswer{"several"}
	if err := service.AnswerOwnedQuestion(input, WorkerOwner{}); err == nil || !strings.Contains(err.Error(), "enter a whole number for Copies") {
		t.Fatalf("text for number = %v", err)
	}

	if sent != nil {
		t.Fatalf("refused answer reached worker: %v", sent)
	}
	input.Answers["number"] = worker.QuestionAnswer{"2"}
	if err := service.AnswerOwnedQuestion(input, WorkerOwner{}); err != nil {
		t.Fatal(err)
	}
	if sent["format"][0] != "Markdown" || sent["number"][0] != "2" {
		t.Fatalf("sent answers = %v", sent)
	}

	input = AnswerQuestionInput{RequestID: "request_one", Text: &text}
	if err := service.AnswerOwnedQuestion(input, WorkerOwner{}); err != nil {
		t.Fatal(err)
	}
	if sent["text"][0] != "Markdown" {
		t.Fatalf("single prompt shorthand = %v", sent)
	}
}

func TestAnswerCoordinatorQuestionOwnershipAndFirstAnswer(t *testing.T) {
	owner := WorkerOwner{OwnerID: "owner", OwnerLabel: "Release planning"}
	for _, test := range []struct {
		name    string
		owner   WorkerOwner
		tuiWins bool
	}{
		{name: "own worker", owner: owner},
		{name: "unowned worker"},
		{name: "TUI first", owner: owner, tuiWins: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, run, request := questionService(t, test.owner)
			value := "pg"
			prompt := worker.QuestionPrompt{ID: "db", Header: "Database", Question: "Which database?", Options: []worker.QuestionOption{
				{Label: "Postgres", Value: &value}, {Label: "SQLite"},
			}}
			var sent []worker.QuestionAnswers
			service.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{prompt}, func(answers worker.QuestionAnswers) error {
				sent = append(sent, answers)
				return nil
			}, nil)
			id := request.request.Questions[0].ID
			input := AnswerQuestionInput{RequestID: "request_one", QuestionID: id, Answers: worker.QuestionAnswers{"db": {"Postgres"}}}
			if test.owner.OwnerID != "" {
				for _, refused := range []struct {
					caller WorkerOwner
					want   string
				}{
					{WorkerOwner{}, "answer it from its conversation or in the TUI"},
					{WorkerOwner{OwnerID: "foreign"}, "belongs to another conversation"},
				} {
					err := service.AnswerOwnedQuestion(input, refused.caller)
					if err == nil || !strings.Contains(err.Error(), refused.want) {
						t.Fatalf("ownership error = %v, want %q", err, refused.want)
					}
				}
			}

			for _, invalid := range []worker.QuestionAnswer{{"HTML"}, {"pg", "SQLite"}} {
				bad := input
				bad.Answers = worker.QuestionAnswers{"db": invalid}
				err := service.AnswerOwnedQuestion(bad, owner)
				if !errors.Is(err, worker.ErrInvalidAnswer) || !strings.Contains(err.Error(), "Postgres") || !strings.Contains(err.Error(), "SQLite") {
					t.Fatalf("refusal with allowed options = %v", err)
				}
			}

			if test.tuiWins {
				if err := service.AnswerQuestion(id, worker.QuestionAnswers{"db": {"pg"}}); err != nil {
					t.Fatal(err)
				}
			} else if err := service.AnswerOwnedQuestion(input, owner); err != nil {
				t.Fatal(err)
			}

			want := "already answered by conversation Release planning"
			if test.tuiWins {
				want = "already answered by the user in the TUI"
			}
			if err := service.AnswerOwnedQuestion(input, owner); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("retry error = %v, want %q", err, want)
			}
			if err := service.AnswerQuestion(id, input.Answers); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("late TUI error = %v, want %q", err, want)
			}

			status, _ := service.Status("request_one")
			question := status.Questions[0]
			if len(sent) != 1 || sent[0]["db"][0] != "pg" || question.AnsweredAt.IsZero() ||
				question.Answers["db"][0] != "pg" || run.worker.OwnerID != test.owner.OwnerID {
				t.Fatalf("sent %v, recorded %+v, owner %+v", sent, question, run.worker.WorkerOwner)
			}
		})
	}
}

func TestConcurrentQuestionAnswersReachRuntimeOnce(t *testing.T) {
	owner := WorkerOwner{OwnerID: "owner", OwnerLabel: "Release planning"}
	service, run, request := questionService(t, owner)
	var sent int
	service.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "What now?"}},
		func(worker.QuestionAnswers) error { sent++; return nil }, nil)
	id := request.request.Questions[0].ID
	answers := worker.QuestionAnswers{"text": {"Continue."}}
	start := make(chan struct{})
	var group sync.WaitGroup
	var tuiError, coordinatorError error
	group.Go(func() { <-start; tuiError = service.AnswerQuestion(id, answers) })
	group.Go(func() {
		<-start
		coordinatorError = service.AnswerOwnedQuestion(AnswerQuestionInput{
			RequestID: "request_one", QuestionID: id, Answers: answers,
		}, owner)
	})
	close(start)
	group.Wait()

	if sent != 1 || (tuiError == nil) == (coordinatorError == nil) ||
		!strings.Contains(errors.Join(tuiError, coordinatorError).Error(), "already answered by") {
		t.Fatalf("runtime writes %d, TUI error %v, coordinator error %v", sent, tuiError, coordinatorError)
	}
}

func TestWaitReturnsEachPendingQuestionUntilTheConversationConfirmsIt(t *testing.T) {
	owner := WorkerOwner{OwnerID: "owner", OwnerLabel: "Release planning"}
	service, run, request := questionService(t, owner)
	observer := service.questionObserver(run, request)
	ask := func(id string) {
		observer.Pending(id, []worker.QuestionPrompt{{ID: "text", Question: id}}, func(worker.QuestionAnswers) error { return nil }, nil)
	}
	firstResult := make(chan RequestStatus, 1)
	firstError := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	go func() {
		result, err := service.WaitRequests(ctx, []string{"request_one"}, owner.OwnerID, false, WaitOptions{})
		firstResult <- result
		firstError <- err
	}()
	ask("first")
	first := <-firstResult
	if err := <-firstError; err != nil || !first.AwaitingAnswer || len(first.Questions) != 1 || first.AckID == "" {
		t.Fatalf("first wait = %+v, %v", first, err)
	}

	// The receiver lost the answer: the next wait without the ack returns
	// the question again, under the same ack ID.
	again, err := service.WaitRequests(ctx, []string{"request_one"}, owner.OwnerID, false, WaitOptions{})
	if err != nil || !again.AwaitingAnswer || again.AckID != first.AckID {
		t.Fatalf("wait without the ack = %+v, %v; want the question again", again, err)
	}
	short, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer stop()
	if _, err := service.WaitRequests(short, []string{"request_one"}, owner.OwnerID, false, WaitOptions{Ack: first.AckID}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait after the ack returned the confirmed question: %v", err)
	}
	if err := service.AnswerQuestion(first.Questions[0].ID, worker.QuestionAnswers{"text": {"go"}}); err != nil {
		t.Fatal(err)
	}

	ask("second")
	pending, err := service.WaitAnyBundle(ctx, owner.OwnerID, "", 0)
	if err != nil || len(pending.Statuses) != 1 || !pending.Statuses[0].AwaitingAnswer || len(pending.Statuses[0].Questions) != 1 ||
		pending.Statuses[0].Questions[0].Prompts[0].Question != "second" {
		t.Fatalf("wait any = %+v, %v", pending, err)
	}
	if err := service.AnswerQuestion(pending.Statuses[0].Questions[0].ID, worker.QuestionAnswers{"text": {"go"}}); err != nil {
		t.Fatal(err)
	}

	service.completeLocked(run, request, "Worker reply.", nil, finishEvidence{})
	finished, err := service.WaitAnyBundle(ctx, owner.OwnerID, pending.ID, 0)
	if err != nil || len(finished.Statuses) != 1 || finished.Statuses[0].AwaitingAnswer || finished.Statuses[0].Reply != "Worker reply." {
		t.Fatalf("final delivery = %+v, %v", finished, err)
	}
}

func TestQuestionEndReasons(t *testing.T) {
	for _, test := range []struct {
		name   string
		want   string
		finish func(*Service, *workerRun, *requestRun, *worker.QuestionObserver, string)
	}{
		{name: "withdrawn", want: "withdrawn by the worker", finish: func(_ *Service, _ *workerRun, _ *requestRun, observer *worker.QuestionObserver, _ string) {
			observer.Resolved("server")
		}},
		{name: "declined", want: "declined by the user", finish: func(s *Service, _ *workerRun, _ *requestRun, _ *worker.QuestionObserver, id string) {
			if err := s.DeclineQuestion(id); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "finished", want: "the request ended (completed) before an answer", finish: func(s *Service, run *workerRun, r *requestRun, _ *worker.QuestionObserver, _ string) {
			s.completeLocked(run, r, "Done.", nil, finishEvidence{})
			run.worker.Closed = true
		}},
		{name: "runtime disconnected", want: "the request ended (failed) before an answer", finish: func(s *Service, run *workerRun, r *requestRun, _ *worker.QuestionObserver, _ string) {
			s.completeLocked(run, r, "", errors.New("Codex App Server disconnected"), finishEvidence{})
		}},
		{name: "canceled", want: "the request ended (canceled) before an answer", finish: func(s *Service, _ *workerRun, _ *requestRun, _ *worker.QuestionObserver, _ string) {
			if _, err := s.Cancel("worker_one", CancelOptions{}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "write failed", want: "send the answer as a follow-up when the request ends", finish: func(s *Service, _ *workerRun, _ *requestRun, _ *worker.QuestionObserver, id string) {
			if err := s.AnswerQuestion(id, worker.QuestionAnswers{"text": {"go"}}); err == nil || !strings.Contains(err.Error(), "expired") {
				t.Fatalf("write failure = %v", err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, run, request := questionService(t, WorkerOwner{})
			observer := service.questionObserver(run, request)
			var writes int
			observer.Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "What now?"}},
				func(worker.QuestionAnswers) error { writes++; return errors.New("broken pipe") }, func() error { return nil })
			id := request.request.Questions[0].ID
			test.finish(service, run, request, observer, id)
			before := writes
			err := service.AnswerSessionQuestion(AnswerQuestionInput{
				RequestID: "request_one", QuestionID: id, Answers: worker.QuestionAnswers{"text": {"go"}},
			}, "private")
			if err == nil || !strings.Contains(err.Error(), test.want) || writes != before {
				t.Fatalf("late answer error = %v, want %q; runtime writes = %d, want %d", err, test.want, writes, before)
			}
			if err := service.AnswerSessionQuestion(AnswerQuestionInput{RequestID: "request_one", QuestionID: "missing"}, "private"); !errors.Is(err, ErrQuestionNotFound) {
				t.Fatalf("unknown question error = %v", err)
			}
		})
	}
}

func TestLateAnswerAfterServiceInterruptionNamesTheRequestOutcome(t *testing.T) {
	service, run, request := questionService(t, WorkerOwner{})
	service.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "What now?"}},
		func(worker.QuestionAnswers) error { return errors.New("late answer reached the old runtime") }, nil)

	recovered, err := NewService(t.Context(), service.stateDir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	input := AnswerQuestionInput{
		RequestID: "request_one", QuestionID: request.request.Questions[0].ID, Answers: worker.QuestionAnswers{"text": {"go"}},
	}
	if err := recovered.AnswerSessionQuestion(input, "Private"); err == nil || !strings.Contains(err.Error(), "the request ended (interrupted) before an answer") {
		t.Fatalf("answer after recovery = %v", err)
	}
}

func TestWaitAnyReturnsPendingQuestionsAndFinishedRepliesTogether(t *testing.T) {
	owner := WorkerOwner{OwnerID: "owner"}
	service, run, request := questionService(t, owner)
	finished := Request{Receipt: Receipt{RequestID: "request_finished", WorkerID: run.worker.ID}, Status: completed, Reply: "Done."}
	service.requests[finished.RequestID] = &requestRun{request: finished}
	run.worker.RequestIDs = append(run.worker.RequestIDs, finished.RequestID)
	service.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "What now?"}},
		func(worker.QuestionAnswers) error { return nil }, nil)

	bundle, err := service.WaitAnyBundle(t.Context(), owner.OwnerID, "", 0)
	results := bundle.Statuses
	if err != nil || len(results) != 2 || results[0].Reply != "Done." || results[0].AwaitingAnswer ||
		!results[1].AwaitingAnswer || results[1].Questions[0].Prompts[0].Question != "What now?" {
		t.Fatalf("wait any = %+v, %v", results, err)
	}
}

func TestSecretQuestionOnlyTheTUIAnswers(t *testing.T) {
	service, run, request := questionService(t, WorkerOwner{})
	service.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{
		{ID: "secret", Header: "Password", Question: "Private instructions", IsSecret: true},
	}, func(worker.QuestionAnswers) error { return nil }, nil)
	list := service.List().Workers[0]
	if !strings.Contains(list.PendingQuestion, "Password (secret") || strings.Contains(list.PendingQuestion, "Private instructions") {
		t.Fatalf("secret question summary = %q", list.PendingQuestion)
	}
	status, err := service.Status("request_one")
	if err != nil {
		t.Fatal(err)
	}
	question := status.CoordinatorResult(true).Questions[0]
	if !question.Secret || question.Prompts[0].Question != "" {
		t.Fatalf("coordinator sees secret question %+v", question)
	}
	input := AnswerQuestionInput{RequestID: "request_one", QuestionID: question.ID, Answers: worker.QuestionAnswers{"secret": {"secret answer"}}}
	if err := service.AnswerSessionQuestion(input, "private"); err == nil || !strings.Contains(err.Error(), "TUI") {
		t.Fatalf("secret answer refusal = %v", err)
	}
	if err := service.AnswerQuestion(question.ID, input.Answers); err != nil {
		t.Fatal(err)
	}
	status, _ = service.Status("request_one")
	if status.Questions[0].State != "answered" || len(status.Questions[0].Answers) != 0 {
		t.Fatalf("secret answer history = %+v", status.Questions[0])
	}
}
