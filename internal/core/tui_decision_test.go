package core

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestTUIQuestionDecisionRejectsWrongAndStaleTargets(t *testing.T) {
	owner := WorkerOwner{OwnerID: "owner", OwnerLabel: "Release planning"}
	for _, ending := range []string{"withdrawn", "answered elsewhere", "worker ended"} {
		t.Run(ending, func(t *testing.T) {
			service, run, request := questionService(t, owner)
			observer := service.questionObserver(run, request)
			answers := worker.QuestionAnswers{"choice": {"Continue"}}
			prompts := []worker.QuestionPrompt{{ID: "choice", Question: "Which direction?"}}
			var answered, declined int
			observer.Pending("first", prompts, func(worker.QuestionAnswers) error { answered++; return nil },
				func() error { declined++; return nil })
			observer.Pending("second", prompts, func(worker.QuestionAnswers) error { answered++; return nil }, nil)
			first, second := request.request.Questions[0].ID, request.request.Questions[1].ID

			for _, target := range []struct{ workerID, requestID string }{
				{"another_worker", "request_one"},
				{"worker_one", "another_request"},
			} {
				if err := service.DecideQuestionForRequest(target.workerID, target.requestID, first, answers, false); err == nil {
					t.Fatalf("answer accepted for wrong target %+v", target)
				}
				if err := service.DecideQuestionForRequest(target.workerID, target.requestID, first, nil, true); err == nil {
					t.Fatalf("decline accepted for wrong target %+v", target)
				}
			}
			if answered != 0 || declined != 0 {
				t.Fatalf("wrong target reached the runtime, answers %d and declines %d", answered, declined)
			}

			var want string
			switch ending {
			case "withdrawn":
				observer.Resolved("first")
				want = "withdrawn by the worker"
			case "answered elsewhere":
				if err := service.AnswerOwnedQuestion(AnswerQuestionInput{
					RequestID: "request_one", QuestionID: first, Answers: answers,
				}, owner); err != nil {
					t.Fatal(err)
				}
				want = "already answered by"
			case "worker ended":
				service.completeLocked(run, request, "Done.", nil, finishEvidence{})
				run.worker.Closed = true
				want = "request ended"
			}

			before := answered
			if err := service.DecideQuestionForRequest("worker_one", "request_one", first, answers, false); err == nil ||
				!strings.Contains(err.Error(), want) {
				t.Fatalf("stale answer returned %v, want %q", err, want)
			}
			if answered != before || declined != 0 {
				t.Fatalf("stale answer reached the runtime, answers %d and declines %d", answered, declined)
			}
			if ending != "worker ended" {
				if err := service.DecideQuestionForRequest("worker_one", "request_one", second, answers, false); err != nil ||
					answered != before+1 {
					t.Fatalf("active sibling question returned %v with %d answers", err, answered)
				}
			}
		})
	}
}

func TestTUIApprovalDecisionRejectsWrongAndStaleTargets(t *testing.T) {
	service, run, request := questionService(t, WorkerOwner{})
	var decisions []runtime.Decision
	service.approvalObserver(run, request).Pending("test", runtime.Operation{Kind: "command"}, func(decision runtime.Decision) error {
		decisions = append(decisions, decision)
		return nil
	})
	id := request.request.Approvals[0].ID
	if err := service.DecideApprovalForRequest("another_worker", "request_one", id, DecisionAllow); err == nil {
		t.Fatal("wrong worker could grant approval")
	}
	if err := service.DecideApprovalForRequest("worker_one", "another_request", id, DecisionAllow); err == nil {
		t.Fatal("wrong request could grant approval")
	}
	if len(decisions) != 0 {
		t.Fatalf("refused approval reached runtime: %v", decisions)
	}
	if err := service.DecideApprovalForRequest("worker_one", "request_one", id, DecisionDeny); err != nil {
		t.Fatal(err)
	}
	if err := service.DecideApprovalForRequest("worker_one", "request_one", id, DecisionAllow); err == nil {
		t.Fatal("stale approval was granted")
	}
	if len(decisions) != 1 || decisions[0] != runtime.Deny {
		t.Fatalf("runtime decisions = %v, want one denial", decisions)
	}
}
