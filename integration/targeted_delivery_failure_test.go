package integration

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// The read end is closed before the CLI starts. A broken pipe at stdout
// proves the server returned a result, but the coordinator received no bytes.
func loseTargetedDelivery(t *testing.T, h *harness, args ...string) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	cmd := h.command(args...)
	cmd.Stdout = writer
	err = cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("expected the CLI's output pipe to break, got %v", err)
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGPIPE {
		t.Fatalf("the CLI did not reach the output boundary: %v", err)
	}
}

func TestTargetedDeliveryRecoversLostOutputAfterServiceCrash(t *testing.T) {
	for _, mode := range []string{"status", "wait", "wait-reply", "reply", "wait-many"} {
		t.Run(mode, func(t *testing.T) {
			h := newSessionFixture(t)
			owner := inClaudeConversation(h, deliveryOwnerSession)
			first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
			waitForDeliveryWorkerReady(h, first.WorkerID)
			var next testReceipt
			switch mode {
			case "status", "wait", "reply":
				loseTargetedDelivery(t, owner, mode, first.RequestID)
			case "wait-reply":
				loseTargetedDelivery(t, owner, "wait", first.RequestID, "--reply")
			case "wait-many":
				next = cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
				waitForDeliveryWorkerReady(h, first.WorkerID)
				loseTargetedDelivery(t, owner, "wait", first.RequestID, next.RequestID)
			}
			if next.RequestID == "" {
				next = cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
				waitForDeliveryWorkerReady(h, first.WorkerID)
			}
			h.crash()
			h.startService()

			results := waitForDelivery(owner)
			if len(results) != 2 || results[0].testReceipt != first || results[1].testReceipt != next ||
				results[0].Status != "completed" || results[1].Status != "completed" {
				t.Fatalf("delivery after lost %s output = %+v, want both %s and %s", mode, results, first.RequestID, next.RequestID)
			}
			status := cliJSON[testRequest](owner, "status", first.RequestID)
			if status.Status != "completed" || status.Reply != "Independent session ready." {
				t.Fatalf("reread by ID = %+v", status)
			}
		})
	}
}

func TestRestartKeepsCanceledRequestDeliverableAfterLostOutput(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", missingAckTask)
	pollUntil(t, func() bool { return cliJSON[testRequest](owner, "status", first.RequestID).Reply == partialReply })
	loseTargetedDelivery(t, owner, "restart", first.RequestID, "--model", "gpt-restarted")
	workers := cliJSON[core.WorkerList](owner, "list").Workers
	var successor core.Worker
	for _, w := range workers {
		if w.ID != first.WorkerID {
			successor = w
		}
	}
	if successor.ID == "" {
		t.Fatalf("restart did not create its successor: %+v", workers)
	}
	h.crash()
	h.startService()

	results := waitForDelivery(owner)
	want := map[string]string{first.RequestID: "canceled", successor.LatestRequestID: "interrupted"}
	if len(results) != len(want) {
		t.Fatalf("delivery after lost restart response = %+v, want canceled request and interrupted successor", results)
	}
	for _, result := range results {
		if status, ok := want[result.RequestID]; !ok || status != result.Status {
			t.Fatalf("unexpected delivery = %+v", result)
		}
		delete(want, result.RequestID)
	}
	old := cliJSON[core.CoordinatorRequest](owner, "status", first.RequestID)
	if old.Status != "canceled" || old.RestartedAs == nil || old.RestartedAs.RequestID != successor.LatestRequestID {
		t.Fatalf("old request does not preserve the successor link: %+v", old)
	}
}

func TestTargetedReadByNonOwnerKeepsNewOwnersUnbundledResult(t *testing.T) {
	for _, mode := range []string{"status", "wait"} {
		t.Run(mode, func(t *testing.T) {
			h := newSessionFixture(t)
			former := inClaudeConversation(h, deliveryOwnerSession)
			owner := inClaudeConversation(h, deliveryOtherSession)
			unknown := inClaudeConversation(h, "")
			first := cliJSON[testReceipt](former, "start", "--repo", h.repo, "--task", independent)
			waitForDeliveryWorkerReady(h, first.WorkerID)
			second := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
			waitForDeliveryWorkerReady(h, first.WorkerID)
			reader := former
			if mode == "wait" {
				reader = unknown
			}
			result := cliJSON[core.CoordinatorRequest](reader, mode, first.RequestID)
			if result.Status != "completed" || result.AckID != "" {
				t.Fatalf("non-owner read should be allowed but cannot confirm the result: %+v", result)
			}

			results := waitForDelivery(owner)
			if len(results) != 2 || results[0].testReceipt != first || results[1].testReceipt != second {
				t.Fatalf("non-owner %s consumed new owner's result: %+v", mode, results)
			}
		})
	}
}

func TestLastResultCanBeAcknowledgedAfterWorkerIsClosed(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	result := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID)
	if result.Status != "completed" || result.AckID == "" {
		t.Fatalf("finished result must have an ack ID: %+v", result)
	}
	if out, err := owner.command("close", first.WorkerID).CombinedOutput(); err != nil {
		t.Fatalf("close: %v\n%s", err, out)
	}
	h.crash()
	h.startService()
	for range 2 {
		if out, err := owner.command("ack", result.AckID).CombinedOutput(); err != nil {
			t.Fatalf("standalone ack after close and restart: %v\n%s", err, out)
		}
	}
	// The acknowledgement must have removed the result from automatic
	// delivery, while the result itself stays readable by ID.
	later := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	requireDelivery(t, waitForDelivery(owner), later, "completed")
	if byID := cliJSON[testRequest](owner, "status", first.RequestID); byID.Status != "completed" {
		t.Fatalf("archived result by ID = %+v", byID)
	}
}
