package core

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const copilotApprovalRefusal = "Copilot CLI workers cannot ask for approvals because an answer cannot change what the sandbox allows"

func TestCopilotApprovalsAreRefusedInStartProfileAndCapabilities(t *testing.T) {
	copilot.EnableForTest(t)
	service := capabilityService(t, map[Runtime]string{RuntimeCopilot: "1.0.125"})
	repository := initStartupTestRepository(t)
	for _, role := range []string{readOnly, writing} {
		capabilities := capabilitiesOf(t, service, RuntimeCopilot, role)
		if capabilities.Approvals.Support != worker.Unsupported || capabilities.Approvals.Reason != copilotApprovalRefusal {
			t.Errorf("%s approvals = %+v", role, capabilities.Approvals)
		}
		if capabilities.Questions.Support != worker.Supported {
			t.Errorf("%s questions = %+v", role, capabilities.Questions)
		}

		runtime := RuntimeCopilot
		profile, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "copilot-" + role, Runtime: &runtime, Role: &role})
		if err != nil {
			t.Fatal(err)
		}
		for _, options := range []StartInput{
			{Runtime: runtime, Role: role, AskApprovals: true},
			{Profile: profile.Name, AskApprovals: true},
		} {
			options.Repository, options.Task = repository, "Read."
			if _, err := service.Start(options); err == nil || !strings.Contains(err.Error(), copilotApprovalRefusal) {
				t.Errorf("start %s with profile %q = %v", role, options.Profile, err)
			}
			if _, err := service.PreviewWorkerStart(options.Options()); err == nil || !strings.Contains(err.Error(), copilotApprovalRefusal) {
				t.Errorf("preview %s with profile %q = %v", role, options.Profile, err)
			}
		}
	}
}

func TestRestartIntoCopilotRefusesInheritedApprovalsBeforeCancel(t *testing.T) {
	copilot.EnableForTest(t)
	service, run, request := questionService(t, WorkerOwner{})
	run.worker.Role, run.worker.Runtime, run.worker.AskApprovals = writing, RuntimeOpenCode, true
	_, err := service.RestartRequest(t.Context(), RestartInput{RequestID: request.request.RequestID, Runtime: RuntimeCopilot})
	if err == nil || !strings.Contains(err.Error(), copilotApprovalRefusal) {
		t.Fatalf("restart into Copilot = %v", err)
	}
	status, err := service.Status(request.request.RequestID)
	if err != nil || status.Status != working {
		t.Fatalf("original request = %s, %v", status.Status, err)
	}
}
