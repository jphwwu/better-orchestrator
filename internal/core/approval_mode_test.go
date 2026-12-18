package core

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerApprovalChoiceSurvivesServiceRestart(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	service, stop := approvalModeTestService(t, stateDir, RuntimeCodex, true)

	var input StartInput
	if err := json.Unmarshal([]byte(`{"role":"writing","task":"Initial task.","ask_approvals":true,"submission_id":"approval-mode"}`), &input); err != nil {
		t.Fatal(err)
	}
	input.Repository = initStartupTestRepository(t)
	first, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	assertWorkerApprovalChoice(t, service, first, true)

	inputWithoutApproval := StartInput{Repository: input.Repository, Role: input.Role, Task: input.Task, SubmissionID: input.SubmissionID}
	if _, err := service.Start(inputWithoutApproval); err == nil {
		t.Error("reusing a submission ID with a different approval choice succeeded")
	}

	stop()
	restarted, _ := approvalModeTestService(t, stateDir, RuntimeCodex, true)
	replay, err := restarted.Start(input)
	if err != nil || !reflect.DeepEqual(replay, first) {
		t.Fatalf("replayed start = %+v, %v, want %+v", replay, err, first)
	}
	followUp, err := restarted.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Follow-up task."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	assertWorkerApprovalChoice(t, restarted, followUp, true)
}

func TestWorkerApprovalChoiceAppliesToAllRuntimes(t *testing.T) {
	t.Parallel()
	for _, runtime := range []Runtime{RuntimeCodex, RuntimeOpenCode, RuntimeClaudeCode} {
		t.Run(string(runtime), func(t *testing.T) {
			repository := initStartupTestRepository(t)
			for _, sample := range []struct {
				name  string
				role  string
				optIn bool
				want  bool
			}{
				{"default writing", "writing", false, false},
				{"opted-in writing", "writing", true, true},
				{"read-only", "read-only", true, false},
			} {
				t.Run(sample.name, func(t *testing.T) {
					service, _ := approvalModeTestService(t, t.TempDir(), runtime, sample.want)
					receipt, err := service.Start(StartInput{
						Repository: repository, Runtime: runtime, Role: sample.role, AskApprovals: sample.optIn, Task: "Start.",
					})
					if err != nil {
						t.Fatal(err)
					}

					assertWorkerApprovalChoice(t, service, receipt, sample.want)
				})
			}
		})
	}
}

func approvalModeTestService(t *testing.T, stateDir string, runtime Runtime, want bool) (*Service, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.backends.Register(worker.Runtime(runtime), &approvalModeTestBackend{want: want})
	stop := func() {
		cancel()
		service.WaitForShutdown()
	}
	t.Cleanup(stop)

	return service, stop
}

func assertWorkerApprovalChoice(t *testing.T, service *Service, receipt Receipt, want bool) {
	t.Helper()
	if request, err := service.Wait(t.Context(), receipt.RequestID); err != nil || request.Status != completed {
		t.Fatalf("request = %+v, %v", request, err)
	}
	status, err := service.Status(receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	list := service.List().Workers
	if len(list) != 1 || list[0].ID != receipt.WorkerID {
		t.Fatalf("worker list = %+v", list)
	}
	for _, response := range []any{status, list[0]} {
		payload, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		var mode struct {
			AskApprovals *bool `json:"ask_approvals"`
		}
		if err := json.Unmarshal(payload, &mode); err != nil || mode.AskApprovals == nil || *mode.AskApprovals != want {
			t.Fatalf("want ask_approvals=%t in %s, %v", want, payload, err)
		}
	}
}

type approvalModeTestBackend struct {
	shutdownBackend
	want bool
}

func (b *approvalModeTestBackend) Run(_ worker.Session, request worker.Request) (worker.Session, string, error) {
	if request.Descriptor.AskApprovals != b.want {
		return nil, "", errors.New("the approval choice did not reach the runtime")
	}

	return nil, "Done.", nil
}
