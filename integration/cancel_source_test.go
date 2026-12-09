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

// A private session cannot reach another session's worker at all.
func TestCancelRefusesForeignAndUnownedWorkersOfTheSharedService(t *testing.T) {
	h := newSessionFixture(t)
	caller := inCodexThread(h, deliveryOwnerSession)
	session := connectSession(caller, "Caller", "--shared")

	reasons := []string{"another conversation", "no owning conversation"}
	for index, owner := range []*harness{inClaudeConversation(h, deliveryOtherSession), inClaudeConversation(h, "")} {
		receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", missingAckTask)
		pollUntil(t, func() bool {
			return cliJSON[testRequest](owner, "status", receipt.RequestID).Reply == partialReply
		})

		output, err := caller.command("cancel", receipt.WorkerID).CombinedOutput()
		if err == nil || !strings.Contains(string(output), "worker cancel refused") || !strings.Contains(string(output), reasons[index]) {
			t.Fatalf("CLI refusal = %q, %v", output, err)
		}
		expectMCPRequestError(h, session, "cancel_worker", map[string]string{"worker_id": receipt.WorkerID}, reasons[index])

		if status := cliJSON[canceledRequest](owner, "status", receipt.RequestID); status.Status == "canceled" || status.Status == "canceling" || status.CanceledBy != nil {
			t.Fatalf("refused cancels changed the request: %+v", status)
		}
	}
}
