package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/redact/redacttest"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestDiagnosticSecretsQuestionChoices(t *testing.T) {
	t.Parallel()
	const first, second = "northFixtureSouth", "eastFixtureWest"
	check := func(surface string, view any) {
		t.Helper()
		data, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		redacttest.Check(t, surface, string(data), "fixture-control", "northFixture", "South", "eastFixture", "West", "v8K")
	}
	s, run, request := questionService(t, WorkerOwner{})
	request.output.Filter = redact.New([]string{first, second, "v8K"})
	value := first
	prompts := []worker.QuestionPrompt{
		{ID: first, Header: "fixture-control " + first, Question: "fixture-control " + second, Options: []worker.QuestionOption{
			{Label: first, Description: "detail v8K", Value: &value}, {Label: second}, {Label: "[1] [redacted]"},
		}},
		{ID: second, Question: "Notes?", Kind: worker.AnswerKind(first)},
	}
	observer := s.questionObserver(run, request)
	var sent worker.QuestionAnswers
	observer.Pending("form", prompts, func(answers worker.QuestionAnswers) error {
		if selected := answers[first]; len(selected) == 1 && selected[0] == first {
			return worker.InvalidAnswer("fixture-control refused %s", first)
		}
		sent = answers
		return nil
	}, nil)
	observer.Rejected("unsupported", prompts)
	check("question list", s.List())
	check("pending TUI", s.Snapshot())
	checkpoint := func() {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(s.stateDir, "request_one.json"))
		if err != nil {
			t.Fatal(err)
		}
		check("question checkpoint", json.RawMessage(data))
	}
	checkpoint()
	status, err := s.Status("request_one")
	if err != nil {
		t.Fatal(err)
	}
	result := status.CoordinatorResult(true)
	check("pending coordinator", result)
	q := result.Questions[0]
	prompt := q.Prompts[0]
	if prompt.ID == q.Prompts[1].ID || prompt.Options[0].Answer() == prompt.Options[1].Answer() ||
		prompt.Options[0].Answer() == prompt.Options[2].Answer() {
		t.Fatal("masking made distinct prompts or choices indistinguishable")
	}
	answers := worker.QuestionAnswers{prompt.ID: {"invalid"}, second: {"note v8K"}}
	err = s.AnswerQuestion(q.ID, answers)
	if !errors.Is(err, worker.ErrInvalidAnswer) || sent != nil {
		t.Fatal("invalid choice reached the runtime or lost its error type")
	}
	check("allowed options", err.Error())
	answers[prompt.ID] = worker.QuestionAnswer{prompt.Options[0].Answer()}
	err = s.AnswerQuestion(q.ID, answers)
	if !errors.Is(err, worker.ErrInvalidAnswer) {
		t.Fatal("the runtime did not receive the original option value")
	}
	check("runtime refusal", err.Error())
	answers[prompt.ID] = worker.QuestionAnswer{prompt.Options[1].Answer()}
	if err := s.AnswerSessionQuestion(AnswerQuestionInput{RequestID: "request_one", Answers: answers}, "fixture-control "+first); err != nil {
		t.Fatal("could not answer using displayed and original identifiers")
	}
	if len(sent[first]) != 1 || sent[first][0] != second || len(sent[second]) != 1 || sent[second][0] != "note v8K" {
		t.Fatal("the runtime did not receive the original identifiers and answers")
	}
	checkpoint()
	recorded := request.request.Questions[0]
	check("answered question", recorded)
	if got := recorded.Answers[prompt.ID]; len(got) != 1 || got[0] != prompt.Options[1].Answer() {
		t.Fatal("recorded answer no longer matches the displayed choice")
	}
}

func TestDiagnosticSecretsQuestionRecovery(t *testing.T) {
	t.Parallel()
	s, _, request := questionService(t, WorkerOwner{})
	const id = "token=oldFragmentA"
	request.request.Questions = []Question{{
		ID: "question_one", State: "answered",
		Prompts: []worker.QuestionPrompt{{ID: id, Header: "fixture-control", Question: "Authorization: Bearer oldFragmentB"}},
		Answers: worker.QuestionAnswers{id: {"password=oldFragmentC"}},
	}}
	if err := s.checkpoint(&request.request); err != nil {
		t.Fatal(err)
	}
	bundle := deliveryBundle{ID: "bundle_old", Content: []RequestStatus{{Request: request.request}}}
	if err := s.writeBundleFile(bundle.ID+".json", bundle); err != nil {
		t.Fatal(err)
	}
	restored := newService(t.Context(), s.stateDir, "", "")
	if err := restored.restoreHistory(); err != nil {
		t.Fatal(err)
	}
	restored.restoreBundles()
	status, err := restored.Status("request_one")
	if err != nil {
		t.Fatal(err)
	}
	for surface, view := range map[string]any{"history": status, "wait replay": restored.bundles[bundle.ID]} {
		data, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		redacttest.Check(t, surface, string(data), "fixture-control", "oldFragmentA", "oldFragmentB", "oldFragmentC")
	}
}

func TestDiagnosticSecretsStoppedReply(t *testing.T) {
	t.Parallel()
	s, run, request := questionService(t, WorkerOwner{})
	const fragment = "northFixtureSouth"
	const partial = "fixture-control " + fragment
	request.output.Filter = redact.New([]string{fragment + "!"})
	if got, err := s.finishRuntimeOutput(request, partial, nil); err != nil || got != partial {
		t.Fatal("a completed reply lost an ordinary suffix")
	}
	failedReply, err := s.finishRuntimeOutput(request, partial, worker.ErrInterrupted)
	if !errors.Is(err, worker.ErrInterrupted) {
		t.Fatal("lost the interruption error")
	}
	redacttest.Check(t, "interrupted reply", failedReply, "fixture-control", "northFixture", "South")
	s.recordThinking(run, request, runtime.ThinkingUpdate{ItemID: "thought", Delta: partial})
	s.recordToolUpdate(run, request, runtime.ToolUpdate{ItemID: "step", Kind: "exec", Status: "running", Delta: partial}, RequestRevision{})
	if _, err := s.Cancel(run.worker.ID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	s.recordThinking(run, request, runtime.ThinkingUpdate{ItemID: "thought", Done: true})
	s.recordToolUpdate(run, request, runtime.ToolUpdate{ItemID: "step", Status: canceled}, RequestRevision{})
	redacttest.Check(t, "canceled thinking", request.request.thinking[0].Text, "fixture-control", "northFixture", "South")
	redacttest.Check(t, "canceled tool", request.request.ToolGroups[0].Output, "fixture-control", "northFixture", "South")
	reply, err := s.finishRuntimeOutput(request, partial, nil)
	if err != nil {
		t.Fatal(err)
	}
	redacttest.Check(t, "canceled reply", reply, "fixture-control", "northFixture", "South")
	s.mu.Lock()
	s.completeLocked(run, request, reply, nil, finishEvidence{})
	s.mu.Unlock()
	data, err := os.ReadFile(filepath.Join(s.stateDir, "request_one.json"))
	if err != nil {
		t.Fatal(err)
	}
	redacttest.Check(t, "canceled checkpoint", string(data), "fixture-control", "northFixture", "South")
}
