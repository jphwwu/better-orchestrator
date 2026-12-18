package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestNoQuestionsAnswersTextAndDeclinesOnlySupportedForms(t *testing.T) {
	t.Parallel()
	text := worker.QuestionPrompt{ID: "text", Question: "Which output?"}
	other := worker.QuestionPrompt{ID: "text", Question: "Which output?", IsOther: true, Options: options("Markdown")}
	choice := worker.QuestionPrompt{ID: "choice", Question: "Which output?", Options: options("Markdown")}
	number := worker.QuestionPrompt{ID: "number", Question: "How many?", Kind: worker.AnswerInteger}
	optionalNumber := number
	optionalNumber.Optional = true
	secret := worker.QuestionPrompt{ID: "secret", Header: "Password", IsSecret: true}
	const assumption = "Decide yourself and name the assumption in your reply."

	for _, test := range []struct {
		name      string
		prompts   []worker.QuestionPrompt
		form      bool
		refuses   bool
		wantState string
		want      worker.QuestionAnswers
	}{
		{name: "Codex text", prompts: []worker.QuestionPrompt{text}, wantState: "answered", want: worker.QuestionAnswers{"text": {assumption}}},
		{name: "Codex other", prompts: []worker.QuestionPrompt{other}, wantState: "answered", want: worker.QuestionAnswers{"text": {assumption}}},
		{name: "Codex choice", prompts: []worker.QuestionPrompt{text, choice}, wantState: "pending"},
		{name: "Codex number", prompts: []worker.QuestionPrompt{number}, wantState: "pending"},
		{name: "OpenCode text and optional number", prompts: []worker.QuestionPrompt{text, optionalNumber}, form: true,
			wantState: "answered", want: worker.QuestionAnswers{"text": {assumption}}},
		{name: "OpenCode required choice", prompts: []worker.QuestionPrompt{choice}, form: true, wantState: "declined"},
		{name: "OpenCode required number", prompts: []worker.QuestionPrompt{number}, form: true, wantState: "declined"},
		{name: "OpenCode form rejects text", prompts: []worker.QuestionPrompt{text}, form: true, refuses: true, wantState: "declined"},
		{name: "Codex secret stays in TUI", prompts: []worker.QuestionPrompt{secret}, wantState: "pending"},
		{name: "OpenCode secret form is declined", prompts: []worker.QuestionPrompt{text, secret}, form: true, wantState: "declined"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, run, request := questionService(t, WorkerOwner{})
			run.worker.NoQuestions = true
			notifications, stop := service.WatchAttention(AttentionWatchOptions{})
			defer stop()

			var answers worker.QuestionAnswers
			var declines int
			var decline func() error
			if test.form {
				decline = func() error { declines++; return nil }
			}
			service.questionObserver(run, request).Pending("server", test.prompts, func(received worker.QuestionAnswers) error {
				if test.refuses {
					return worker.InvalidAnswer("text is too long")
				}
				answers = received
				return nil
			}, decline)

			status, err := service.Status("request_one")
			if err != nil {
				t.Fatal(err)
			}
			question := status.CoordinatorResult(false).Questions[0]
			if question.State != test.wantState || !reflect.DeepEqual(answers, test.want) ||
				(question.State == "declined") != (declines == 1) {
				t.Fatalf("question = %+v, runtime answers %v, declines %d", question, answers, declines)
			}
			if test.wantState != "pending" && (question.AnsweredBy != "no-questions" || question.AnsweredAt.IsZero()) {
				t.Fatalf("automatic decision attribution = %+v", question)
			}

			select {
			case <-notifications:
				if test.wantState != "pending" {
					t.Fatal("automatic decision raised a notification")
				}
			default:
				if test.wantState == "pending" {
					t.Fatal("pending question did not raise its usual notification")
				}
			}
		})
	}
}

type noQuestionsTestBackend struct{ shutdownBackend }

func (noQuestionsTestBackend) Run(_ worker.Session, request worker.Request) (worker.Session, string, error) {
	charter := request.Descriptor.Charter(request.Checkout)
	if !strings.Contains(charter, "Do not ask questions") || !strings.Contains(charter, "state your assumptions in your reply") {
		return nil, "", errors.New("the no-questions instruction did not reach the runtime")
	}
	return nil, "Done.", nil
}

func TestNoQuestionsProfileReachesEachRuntimeAndFollowUps(t *testing.T) {
	t.Parallel()
	for _, runtime := range []Runtime{RuntimeCodex, RuntimeOpenCode, RuntimeClaudeCode} {
		t.Run(string(runtime), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			dir := t.TempDir()
			service, err := NewService(ctx, dir, "", "")
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			t.Cleanup(func() { cancel(); service.WaitForShutdown() })
			service.backends.Register(worker.Runtime(runtime), &noQuestionsTestBackend{})
			enabled := true
			profile := WorkerProfileInput{Name: "unattended", Runtime: &runtime, NoQuestions: &enabled}
			if _, err := service.SaveWorkerProfile(profile); err != nil {
				t.Fatal(err)
			}
			preview, err := service.PreviewWorkerStart(WorkerStartOptions{Profile: profile.Name})
			if err != nil || !preview.NoQuestions {
				t.Fatalf("profile preview = %+v, %v", preview, err)
			}

			first, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Profile: profile.Name, Task: "Start."})
			if err != nil {
				t.Fatal(err)
			}
			if status, err := service.WaitStatus(t.Context(), first.RequestID); err != nil || status.Status != completed || !status.NoQuestions {
				t.Fatalf("first request = %+v, %v", status, err)
			}

			enabled = false
			if _, err := service.EditWorkerProfile(profile); err != nil {
				t.Fatal(err)
			}
			followUp, err := service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Follow up."}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			if status, err := service.WaitStatus(t.Context(), followUp.RequestID); err != nil || status.Status != completed || !status.NoQuestions {
				t.Fatalf("follow-up = %+v, %v", status, err)
			}

			data, err := os.ReadFile(filepath.Join(dir, workerProfilesFile))
			var saved []map[string]json.RawMessage
			if err != nil || json.Unmarshal(data, &saved) != nil || len(saved) != 1 || saved[0]["no_questions"] != nil {
				t.Fatalf("disabled profile file: %s (%v)", data, err)
			}
		})
	}
}
