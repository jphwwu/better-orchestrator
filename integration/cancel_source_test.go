package integration

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type canceledRequest struct {
	testRequest
	Incomplete bool               `json:"incomplete"`
	CanceledBy *core.CancelSource `json:"canceled_by"`
}

func TestCanceledRequestKeepsItsPartialReplyAndNamesWhoCanceledIt(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", missingAckTask)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", first.RequestID).Reply == partialReply
	})
	cliJSON[cancelReceipt](h, "cancel", first.WorkerID)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", first.RequestID).Status == "canceled"
	})

	command := h.command("wait", first.RequestID, "--reply")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	stdout, err := command.Output()
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) || exitError.ExitCode() != 1 {
		t.Fatalf("wait --reply of a canceled request = %v, want exit code 1", err)
	}
	if !strings.HasPrefix(string(stdout), partialReply) || !strings.Contains(string(stdout), "Incomplete reply") {
		t.Fatalf("wait --reply stdout = %q, want the partial reply marked incomplete", stdout)
	}
	for _, want := range []string{"request canceled", "canceled by the coordinating agent", "incomplete"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("wait --reply stderr = %q, lacks %q", stderr.String(), want)
		}
	}

	status := cliJSON[canceledRequest](h, "status", first.RequestID)
	if !status.Incomplete || status.Reply != partialReply || status.CanceledBy == nil || status.CanceledBy.Source != core.CancelFromCoordinator ||
		status.CanceledBy.OwnerLabel == "" || status.CanceledBy.OwnerID != "" || status.CanceledBy.At.IsZero() {
		t.Fatalf("status = %+v, canceled by %+v; want the coordinating agent's label without its owner ID", status, status.CanceledBy)
	}

	session := connectMCP(h)
	waited := mcpJSON[canceledRequest](h, session, "wait_for_reply", map[string]any{"request_id": first.RequestID})
	if waited.Reply != partialReply || !waited.Incomplete || waited.CanceledBy == nil || waited.CanceledBy.Source != core.CancelFromCoordinator {
		t.Fatalf("wait_for_reply = %+v, canceled by %+v; want the partial reply flagged incomplete", waited, waited.CanceledBy)
	}
}

// A coordinating agent cannot cancel another conversation's worker; an
// unowned worker is anyone's to cancel. A private session cannot reach
// another session's worker at all.
func TestCancelRefusesOnlyWorkersOfAnotherConversation(t *testing.T) {
	h := newSessionFixture(t)
	caller := inCodexThread(h, deliveryOwnerSession)
	session := connectSession(caller, "Caller", "--shared")
	foreign := inClaudeConversation(h, deliveryOtherSession)

	for _, tc := range []struct {
		name    string
		owner   *harness
		caller  *harness
		refusal string
	}{
		{"worker of another conversation", foreign, caller, "worker belongs to another conversation"},
		{"owned worker, caller without conversation", foreign, h, "worker belongs to a conversation"},
		{"unowned worker", h, caller, ""},
		{"unowned worker, caller without conversation", h, h, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := cliJSON[testReceipt](tc.owner, "start", "--repo", h.repo, "--task", missingAckTask)
			pollUntil(t, func() bool {
				return cliJSON[testRequest](tc.owner, "status", receipt.RequestID).Reply == partialReply
			})

			output, err := tc.caller.command("cancel", receipt.WorkerID).CombinedOutput()
			if tc.refusal == "" {
				if err != nil {
					t.Fatalf("CLI cancel = %q, %v", output, err)
				}
				pollUntil(t, func() bool {
					return cliJSON[testRequest](tc.owner, "status", receipt.RequestID).Status == "canceled"
				})
				return
			}

			if err == nil || !strings.Contains(string(output), "worker cancel refused") || !strings.Contains(string(output), tc.refusal) {
				t.Fatalf("CLI refusal = %q, %v", output, err)
			}
			if tc.caller == caller {
				expectMCPRequestError(h, session, "cancel_worker", map[string]string{"worker_id": receipt.WorkerID}, tc.refusal)
			}
			if status := cliJSON[canceledRequest](tc.owner, "status", receipt.RequestID); status.Status == "canceled" || status.Status == "canceling" || status.CanceledBy != nil {
				t.Fatalf("refused cancels changed the request: %+v", status)
			}
		})
	}
}
