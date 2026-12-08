package integration

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestWaitReplyPrintsOnlyTheReplyAndCountsAsDelivery(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	started := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)

	command := owner.command("wait", started.RequestID, "--reply")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	stdout, err := command.Output()
	if err != nil || stderr.Len() != 0 || string(stdout) != "Independent session ready." {
		t.Fatalf("wait --reply = stdout %q, stderr %q, error %v", stdout, stderr.String(), err)
	}

	next := cliJSON[testReceipt](owner, "submit", "--worker", started.WorkerID, "--task", independent)
	requireDelivery(t, waitForDelivery(owner), next, "completed")

	result := cliJSON[testRequest](owner, "wait", started.RequestID)
	if result.testReceipt != started || result.Status != "completed" || result.Reply != string(stdout) {
		t.Fatalf("wait = %+v, want the completed request %s with reply %q", result, started.RequestID, stdout)
	}
}

func TestWaitReplyReportsTheFailedRequestOnStderr(t *testing.T) {
	h := newSessionFixture(t)
	started := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", failedUsageTask)

	command := h.command("wait", started.RequestID, "--reply")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	stdout, err := command.Output()
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) || exitError.ExitCode() != 1 || len(stdout) != 0 {
		t.Fatalf("wait --reply = stdout %q, stderr %q, error %v", stdout, stderr.String(), err)
	}

	if message := stderr.String(); !strings.Contains(message, "failed") || !strings.Contains(message, "Intentional fixture failure.") {
		t.Fatalf("wait --reply stderr = %q, want the failed status and fixture error", message)
	}
}
