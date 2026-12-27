package integration

import (
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCoordinatorAnswersWorkerQuestionOverCLI(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	foreign := inClaudeConversation(h, deliveryOtherSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", pendingQuestionTask,
		"--conversation-label", "Release planning")
	question := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID, "--timeout", "8")
	if !question.AwaitingAnswer || len(question.Questions) != 1 {
		t.Fatalf("question wait = %+v", question)
	}

	list := cliJSON[core.WorkerList](owner, "list")
	if len(list.Workers) != 1 || list.Workers[0].PendingQuestion != "What output format?" {
		t.Fatalf("worker list = %+v", list)
	}
	output, err := foreign.command("answer", first.RequestID, "--text", "Markdown").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "worker belongs to another conversation") {
		t.Fatalf("foreign answer = %q, %v", output, err)
	}

	secondWait := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID, "--timeout", "1", "--ack", question.AckID)
	if !secondWait.WaitTimedOut || secondWait.AwaitingAnswer {
		t.Fatalf("question woke wait again: %+v", secondWait)
	}

	cliJSON[struct{}](owner, "answer", first.RequestID, "--text", "Markdown")
	id := question.Questions[0].ID
	output, err = owner.command("answer", first.RequestID, "--question", id, "--answer", "format=Markdown").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "already answered by conversation Release planning") {
		t.Fatalf("second answer = %q, %v", output, err)
	}
	status := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID)
	if status.Status != "completed" || status.Reply != "Received: Markdown" {
		t.Fatalf("reply after answering = %+v", status)
	}
	if got := status.Questions[0]; got.State != "answered" || !slices.Equal(got.Answers["format"], []string{"Markdown"}) {
		t.Fatalf("question history = %+v", got)
	}
}

func TestPrivateMCPWaitReturnsAndAnswersWorkerQuestion(t *testing.T) {
	h := newSessionFixture(t)
	session := connectSession(h, "question-fixture")
	receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "task": pendingQuestionTask,
	})
	input := map[string]any{"request_id": receipt.RequestID, "timeout_seconds": 8}
	waited := mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", input)
	if !waited.AwaitingAnswer || len(waited.Questions) != 1 {
		t.Fatalf("private wait = %+v", waited)
	}

	list := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{})
	if len(list.Workers) != 1 || list.Workers[0].PendingQuestion != "What output format?" {
		t.Fatalf("private worker list = %+v", list)
	}
	mcpJSON[struct{}](h, session, "answer_question", map[string]any{
		"request_id": receipt.RequestID, "question_id": waited.Questions[0].ID,
		"answers": map[string]string{"format": "Markdown"},
	})
	status := mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", input)
	if status.Status != "completed" || status.Reply != "Received: Markdown" {
		t.Fatalf("private reply after answering = %+v", status)
	}
	if status.Questions[0].State != "answered" || status.Questions[0].AnsweredBy != "coordinating agent" {
		t.Fatalf("private answer = %+v", status.Questions[0])
	}
}

func TestNoQuestionsAnswersCodexWithoutStoppingTheWait(t *testing.T) {
	h := newSessionFixture(t)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", pendingQuestionTask, "--no-questions")
	result := cliJSON[core.CoordinatorRequest](h, "wait", receipt.RequestID, "--timeout", "8")
	const reply = "Received: Decide yourself and name the assumption in your reply."
	if result.Status != "completed" || result.AwaitingAnswer || result.Reply != reply || !result.NoQuestions {
		t.Fatalf("automatic answer result = %+v", result)
	}
	if len(result.Questions) != 1 || result.Questions[0].State != "answered" || result.Questions[0].AnsweredBy != "no-questions" {
		t.Fatalf("automatic answer history = %+v", result.Questions)
	}
}

func TestTextReplyExplainsPendingQuestionWithoutConsumingIt(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	r := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", pendingQuestionTask)
	pollUntil(t, func() bool {
		status := cliJSON[core.CoordinatorRequest](h, "status", r.RequestID)
		return len(status.Questions) == 1 && status.Questions[0].State == "pending"
	})
	first := cliJSON[core.CoordinatorRequest](h, "wait", r.RequestID, "--timeout", "2")
	if !first.AwaitingAnswer || first.AckID == "" || len(first.Questions) != 1 {
		t.Fatalf("no question: %+v", first)
	}
	for _, args := range [][]string{{"reply", r.RequestID}, {"wait", r.RequestID, "--reply", "--timeout", "1"}} {
		out, err := h.command(args...).CombinedOutput()
		if args[0] == "wait" && !strings.Contains(string(out), "wait timed out") {
			t.Errorf("text wait woke on a question: %q", out)
		}
		if err == nil || !strings.Contains(string(out), "awaiting an answer") || !strings.Contains(string(out), "status "+r.RequestID) {
			t.Errorf("%v: %q, %v", args, out, err)
		}
	}
	repeated := cliJSON[core.CoordinatorRequest](h, "wait", r.RequestID, "--timeout", "2")
	if !repeated.AwaitingAnswer || repeated.AckID != first.AckID || len(repeated.Questions) != 1 || repeated.Questions[0].ID != first.Questions[0].ID {
		t.Fatalf("question lost: %+v", repeated)
	}
}
