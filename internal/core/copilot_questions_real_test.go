package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// TestRealCopilotAsksAndTakesAnswers runs a read-only worker of the service on
// the installed, signed-in Copilot CLI: an answered, a declined and a canceled
// question, and a worker without questions. It needs
// BETTER_ORCHESTRATOR_TEST_REAL_COPILOT=1 and costs about one AI credit.
func TestRealCopilotAsksAndTakesAnswers(t *testing.T) {
	if os.Getenv("BETTER_ORCHESTRATOR_TEST_REAL_COPILOT") != "1" {
		t.Skip("runs a real Copilot CLI and costs credits; set BETTER_ORCHESTRATOR_TEST_REAL_COPILOT=1")
	}
	copilot.EnableForTest(t)
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(userHome, "bo-copilot-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COPILOT_HOME", filepath.Join(root, "unused-home"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	f := &copilotFixture{stateDir: filepath.Join(root, "state"), repo: initStartupTestRepository(t)}
	if err := os.MkdirAll(f.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var homes []string
	t.Cleanup(func() {
		for _, home := range homes {
			copilottest.Unlock(home)
		}
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	f.service = f.open(t)

	const ask = "This is a test of your tools. Ask me with your tool for asking the user which color I prefer, with exactly the choices red and green. Ask once, do not guess and do not ask in plain text. "
	start := func(input StartInput) Receipt {
		t.Helper()
		input.Repository, input.Runtime, input.Model = f.repo, RuntimeCopilot, realCopilotModel
		receipt, err := f.service.Start(input)
		if err != nil {
			t.Fatal(err)
		}
		home := filepath.Join(f.stateDir, "copilot-home", receipt.WorkerID)
		homes = append(homes, home)
		t.Cleanup(func() { realCopilotCredits(t, home) })
		return receipt
	}
	question := func(requestID string) Question {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		status, err := f.service.WaitRequests(ctx, []string{requestID}, "", true, WaitOptions{})
		if err != nil || !status.AwaitingAnswer || len(status.Questions) != 1 {
			t.Fatalf("wait for the question = %s %q %+v, %v", status.Status, status.Reply, status.Questions, err)
		}
		data, _ := json.Marshal(status.Questions[0])
		t.Logf("question: %s", data)
		if !strings.Contains(strings.ToLower(status.Questions[0].Prompts[0].Question), "color") {
			t.Errorf("the question lost its text: %s", data)
		}
		return status.Questions[0]
	}

	answered := start(StartInput{Task: ask + "Then answer with one line: COLOR=<my answer in upper case>."})
	q := question(answered.RequestID)
	if err := f.service.AnswerSessionQuestion(AnswerQuestionInput{
		RequestID: answered.RequestID, QuestionID: q.ID, Answers: worker.QuestionAnswers{q.Prompts[0].ID: {"green"}},
	}, "Coordinator"); err != nil {
		t.Fatal(err)
	}
	if done := realWait(t, f.service, answered.RequestID); done.Status != completed || !strings.Contains(done.Reply, "COLOR=GREEN") {
		t.Errorf("answered question = %s %q %q", done.Status, done.Reply, done.Error)
	}

	next := func(task string) Receipt {
		t.Helper()
		receipt, err := f.service.Submit(SubmitInput{WorkerID: answered.WorkerID, Task: task}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	declined := next(ask + "If I do not answer, go on without it and answer with the line NO ANSWER.")
	if err := f.service.DeclineQuestion(question(declined.RequestID).ID); err != nil {
		t.Fatal(err)
	}
	if done := realWait(t, f.service, declined.RequestID); done.Status != completed || !strings.Contains(done.Reply, "NO ANSWER") {
		t.Errorf("declined question = %s %q %q", done.Status, done.Reply, done.Error)
	}

	open := next(ask + "Then answer DONE.")
	question(open.RequestID)
	began := time.Now()
	if _, err := f.service.Cancel(answered.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	stopped := realWait(t, f.service, open.RequestID)
	t.Logf("the cancel took %s", time.Since(began))
	if stopped.Status != canceled || len(stopped.Questions) != 1 || stopped.Questions[0].State != "expired" {
		t.Errorf("canceled question = %s %q %+v", stopped.Status, stopped.Error, stopped.Questions)
	}
	after := realWait(t, f.service, next("Ask nothing. Which color did I choose in my first answer? Answer with one line: FIRST=<color in upper case>.").RequestID)
	if after.Status != completed || !strings.Contains(after.Reply, "FIRST=GREEN") || strings.Contains(after.Reply, "no recorded result") {
		t.Errorf("request after the cancel = %s %q %q", after.Status, after.Reply, after.Error)
	}

	noQuestions := true
	silent := start(StartInput{NoQuestions: &noQuestions, Task: ask + "If you have no such tool or get no answer, answer with the line NO ANSWER."})
	if done := realWait(t, f.service, silent.RequestID); done.Status != completed || !strings.Contains(done.Reply, "NO ANSWER") {
		t.Errorf("worker without questions = %s %q %q %+v", done.Status, done.Reply, done.Error, done.Questions)
	} else {
		t.Logf("questions of the worker without questions: %+v", done.Questions)
	}
}
