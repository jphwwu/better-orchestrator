package integration

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestWaitReplyPrintsOnlyTheReplyAndLeavesDeliveryPending(t *testing.T) {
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
	waitForDeliveryWorkerReady(h, next.WorkerID)
	requireReceipts(t, waitForDelivery(owner), started, next)

	result := cliJSON[testRequest](owner, "wait", started.RequestID)
	if result.testReceipt != started || result.Status != "completed" || result.Reply != string(stdout) {
		t.Fatalf("wait = %+v, want the completed request %s with reply %q", result, started.RequestID, stdout)
	}
}

func TestCLIReplyReadsFinishedCanceledAndRunningRequests(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)

	finished := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	pollUntil(t, func() bool {
		workers := cliJSON[core.WorkerList](owner, "list").Workers
		return len(workers) == 1 && workers[0].Status == "ready"
	})
	t.Run("finished", func(t *testing.T) {
		output, err := owner.command("reply", finished.RequestID).CombinedOutput()
		if err != nil || string(output) != "Independent session ready." {
			t.Fatalf("reply = %q, %v", output, err)
		}
	})

	requireDelivery(t, waitForDelivery(owner), finished, "completed")
	active := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", missingAckTask)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](owner, "status", active.RequestID).Reply == partialReply
	})
	t.Run("running", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(h.context, eventDeadline)
		defer cancel()
		fixtureCommand := owner.command("reply", active.RequestID)
		command := exec.CommandContext(ctx, fixtureCommand.Path, fixtureCommand.Args[1:]...)
		command.Env = fixtureCommand.Env
		command.Dir = fixtureCommand.Dir

		output, err := command.CombinedOutput()
		if err == nil || !strings.Contains(string(output), "still running") || ctx.Err() != nil {
			t.Fatalf("reply for a running request = %q, %v (context: %v)", output, err, ctx.Err())
		}
	})

	cliJSON[cancelReceipt](owner, "cancel", active.WorkerID)
	requireDelivery(t, waitForDelivery(owner), active, "canceled")

	t.Run("canceled", func(t *testing.T) {
		command := owner.command("reply", active.RequestID)
		var stderr bytes.Buffer
		command.Stderr = &stderr

		stdout, err := command.Output()
		if err == nil || !strings.HasPrefix(string(stdout), partialReply) ||
			!strings.Contains(string(stdout), "Incomplete reply") || !strings.Contains(stderr.String(), "canceled") {
			t.Fatalf("reply = stdout %q, stderr %q, error %v", stdout, stderr.String(), err)
		}
	})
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

// checkTextReplies reads the same finished request twice by ID, through
// both CLI routes, comparing stdout, stderr and the exit status.
func checkTextReplies(t *testing.T, h *harness, id, want string) {
	t.Helper()
	for _, args := range [][]string{{"wait", id, "--reply"}, {"reply", id}} {
		stdout, stderr, err := cliOutput(h, args...)
		if err != nil || stderr != "" || stdout != want {
			t.Errorf("%v = stdout %q, stderr %q, error %v; want stdout %q and exit 0", args, stdout, stderr, err, want)
		}
	}
}
