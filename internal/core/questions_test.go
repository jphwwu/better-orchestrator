package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func options(labels ...string) []worker.QuestionOption {
	options := make([]worker.QuestionOption, len(labels))
	for i, label := range labels {
		options[i] = worker.QuestionOption{Label: label}
	}

	return options
}

func TestValidateAnswers(t *testing.T) {
	t.Parallel()
	question := Question{Prompts: []worker.QuestionPrompt{
		{ID: "format", Header: "Format", Options: options("Plain", "Markdown")},
		{ID: "approach", Header: "Approach", IsOther: true, Optional: true, Options: options("Safe", "Bold")},
		{ID: "extras", Header: "Extras", Multiple: true, IsOther: true, Optional: true, Options: options("A", "B")},
		{ID: "count", Header: "Count", Kind: "integer", Optional: true},
		{ID: "ratio", Header: "Ratio", Kind: "number", Optional: true},
		{ID: "note", Header: "Note", Optional: true},
	}}

	for _, test := range []struct {
		name    string
		answers worker.QuestionAnswers
		want    string
	}{
		{name: "required only", answers: worker.QuestionAnswers{"format": {"Plain"}}},
		{name: "everything", answers: worker.QuestionAnswers{
			"format": {"Markdown"}, "approach": {"Hybrid"}, "extras": {"A", "B"}, "count": {"3"}, "ratio": {"0.5"}, "note": {"x"},
		}},
		{name: "own answer next to options", answers: worker.QuestionAnswers{"format": {"Plain"}, "extras": {"A", "Own"}}},
		{name: "empty optional answers", answers: worker.QuestionAnswers{"format": {"Plain"}, "approach": {""}, "extras": {}, "note": {"  "}}},
		{name: "missing required", answers: worker.QuestionAnswers{"approach": {"Safe"}}, want: "answer each prompt"},
		{name: "blank required", answers: worker.QuestionAnswers{"format": {" "}}, want: "answer each prompt"},
		{name: "text for a closed choice", answers: worker.QuestionAnswers{"format": {"HTML"}}, want: "choose an option"},
		{name: "two answers for a single choice", answers: worker.QuestionAnswers{"format": {"Plain", "Markdown"}}, want: "choose one answer"},
		{name: "two own answers", answers: worker.QuestionAnswers{"format": {"Plain"}, "extras": {"One", "Two"}}, want: "at most one answer of your own"},
		{name: "duplicate answers", answers: worker.QuestionAnswers{"format": {"Plain"}, "extras": {"A", "A"}}, want: "each answer once"},
		{name: "duplicate after trimming", answers: worker.QuestionAnswers{"format": {"Plain"}, "extras": {"A", " A "}}, want: "each answer once"},
		{name: "unknown prompt", answers: worker.QuestionAnswers{"format": {"Plain"}, "other": {"x"}}, want: "only the prompts shown"},
		{name: "text for an integer", answers: worker.QuestionAnswers{"format": {"Plain"}, "count": {"many"}}, want: "whole number"},
		{name: "fraction for an integer", answers: worker.QuestionAnswers{"format": {"Plain"}, "count": {"1.5"}}, want: "whole number"},
		{name: "text for a number", answers: worker.QuestionAnswers{"format": {"Plain"}, "ratio": {"half"}}, want: "enter a number"},
		{name: "not a finite number", answers: worker.QuestionAnswers{"format": {"Plain"}, "ratio": {"Inf"}}, want: "enter a number"},
	} {
		t.Run(test.name, func(t *testing.T) {
			checked, err := validateAnswers(question, test.answers)
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				for id, values := range checked {
					if len(values) == 0 || slices.Contains(values, "") {
						t.Fatalf("the checked answers keep an empty answer for %s: %v", id, checked)
					}
				}
				return
			}

			if err == nil || !strings.Contains(err.Error(), test.want) || !errors.Is(err, worker.ErrInvalidAnswer) {
				t.Fatalf("error = %v, want an invalid answer with %q", err, test.want)
			}
		})
	}
}

func TestValidateAnswersTrimsKeptValues(t *testing.T) {
	t.Parallel()
	question := Question{Prompts: []worker.QuestionPrompt{
		{ID: "count", Header: "Count", Kind: "integer"},
		{ID: "format", Header: "Format", Options: options("Plain")},
	}}

	checked, err := validateAnswers(question, worker.QuestionAnswers{"count": {" 42 "}, "format": {"Plain "}})

	if err != nil || !slices.Equal(checked["count"], []string{"42"}) || !slices.Equal(checked["format"], []string{"Plain"}) {
		t.Fatalf("validateAnswers = %v, %v; want trimmed values", checked, err)
	}
}

func TestQuestionAnswersAcceptStringsAndLists(t *testing.T) {
	t.Parallel()
	var answers worker.QuestionAnswers
	if err := json.Unmarshal([]byte(`{"single":"Plain","several":["A","B"],"none":[]}`), &answers); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(answers["single"], []string{"Plain"}) || !slices.Equal(answers["several"], []string{"A", "B"}) || len(answers["none"]) != 0 {
		t.Fatalf("answers = %v", answers)
	}

	for _, invalid := range []string{`{"a":1}`, `{"a":{"b":"c"}}`, `{"a":[1]}`, `{"a":null,"b":true}`} {
		if err := json.Unmarshal([]byte(invalid), &answers); err == nil {
			t.Fatalf("%s was accepted", invalid)
		}
	}
}

func TestUnrecordedQuestionIsDeclinedSoTheWorkerContinues(t *testing.T) {
	t.Parallel()
	// A missing state directory makes recording the question fail.
	service := &Service{requestState: newRequestState(t.TempDir() + "/missing"), pendingQuestions: make(map[string]pendingQuestion)}
	run := &workerRun{worker: Worker{ID: "worker"}}
	service.workers = []*workerRun{run}
	cancelContext, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := &requestRun{request: Request{Receipt: Receipt{WorkerID: run.worker.ID, RequestID: "request_one"}}, cancelContext: cancelContext}

	var declined, responded bool
	observer := service.questionObserver(run, request)
	observer.Pending("server-one", []worker.QuestionPrompt{{ID: "count", Header: "Count", Kind: worker.AnswerInteger}},
		func(worker.QuestionAnswers) error { responded = true; return nil },
		func() error { declined = true; return nil })

	if !declined || responded {
		t.Fatalf("declined %v, responded %v; want only a decline", declined, responded)
	}
	if len(service.pendingQuestions) != 0 || request.request.Questions[0].State != "expired" {
		t.Fatalf("question must not stay pending: %v, %+v", service.pendingQuestions, request.request.Questions)
	}
}

func TestLateAnswerExplainsWhyTheQuestionCouldNotBeRecorded(t *testing.T) {
	t.Parallel()
	service, run, request := questionService(t, WorkerOwner{})
	service.stateDir += "/missing"
	service.questionObserver(run, request).Pending("server", []worker.QuestionPrompt{{ID: "text", Question: "What now?"}},
		func(worker.QuestionAnswers) error { return nil }, func() error { return nil })

	input := AnswerQuestionInput{RequestID: "request_one", QuestionID: request.request.Questions[0].ID}
	if err := service.AnswerSessionQuestion(input, "Private"); err == nil || err.Error() != "question could not be recorded" {
		t.Fatalf("answer to unrecorded question = %v", err)
	}
}

func TestLateAnswerExplainsWhyTheRuntimeDeclinedAnUnsupportedQuestion(t *testing.T) {
	t.Parallel()
	service, run, request := questionService(t, WorkerOwner{})
	service.questionObserver(run, request).Rejected("server", []worker.QuestionPrompt{{ID: "form", Header: "Unsupported form"}})

	input := AnswerQuestionInput{RequestID: "request_one", QuestionID: request.request.Questions[0].ID}
	if err := service.AnswerSessionQuestion(input, "Private"); err == nil || err.Error() != "the runtime declined an unsupported question" {
		t.Fatalf("answer to unsupported question = %v", err)
	}
}
