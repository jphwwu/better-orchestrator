package integration

import (
	"strings"
	"testing"
)

func TestDeliveryTransfersUndeliveredHistoryToTheNewWorkerOwner(t *testing.T) {
	h := newSessionFixture(t)
	formerOwner := inClaudeConversation(h, deliveryOwnerSession)
	// The same raw ID from another runtime is a different owner.
	newOwner := inCodexThread(h, deliveryOwnerSession)
	started := cliJSON[testReceipt](formerOwner, "start", "--repo", h.repo, "--task", independent)
	requireDelivery(t, waitForDelivery(formerOwner), started, "completed")
	undelivered := cliJSON[testReceipt](formerOwner, "submit", "--worker", started.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, started.WorkerID)

	takeover := cliJSON[testReceipt](newOwner, "submit", "--worker", started.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, started.WorkerID)
	h.crash()
	h.startService()

	// The former owner never confirmed its bundle of the first result.
	results := waitForDelivery(newOwner)
	if len(results) != 3 || results[0].testReceipt != started || results[1].testReceipt != undelivered || results[2].testReceipt != takeover {
		t.Fatalf("new owner received %+v, want %s, %s and %s", results, started.RequestID, undelivered.RequestID, takeover.RequestID)
	}
	requireNoOwnedWorkers(t, <-startDeliveryWait(formerOwner))
}

func TestDeliveryWakesTheFormerOwnersWaitWhenTheirLastWorkerIsTakenOver(t *testing.T) {
	h := newSessionFixture(t)
	formerOwner := inClaudeConversation(h, deliveryOwnerSession)
	newOwner := inClaudeConversation(h, deliveryOtherSession)
	started := cliJSON[testReceipt](formerOwner, "start", "--repo", h.repo, "--task", independent)
	requireDelivery(t, waitForDelivery(formerOwner), started, "completed")
	waiting := startDeliveryWait(formerOwner)
	requireDeliveryWaitBlocked(t, waiting)

	takeover := cliJSON[testReceipt](newOwner, "submit", "--worker", started.WorkerID, "--task", pendingQuestionTask)
	requireNoOwnedWorkers(t, <-waiting)
	cliJSON[cancelReceipt](newOwner, "cancel", started.WorkerID)
	requireDelivery(t, waitForDelivery(newOwner), takeover, "canceled")
}

func TestDeliveryKeepsTheWorkerOwnerAfterSubmissionsFromTheOwnerAndOutsideClaude(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	outsideClaude := inClaudeConversation(h, "")
	started := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	requireDelivery(t, waitForDelivery(owner), started, "completed")

	sameOwner := cliJSON[testReceipt](owner, "submit", "--worker", started.WorkerID, "--task", independent)
	withoutSession := cliJSON[testReceipt](outsideClaude, "submit", "--worker", started.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, started.WorkerID)
	results := waitForDelivery(owner)
	if len(results) != 2 || results[0].testReceipt != sameOwner || results[1].testReceipt != withoutSession {
		t.Fatalf("owner received %+v, want %s and %s", results, sameOwner.RequestID, withoutSession.RequestID)
	}
}

func requireNoOwnedWorkers(t *testing.T, result deliveryOutput) {
	t.Helper()
	if result.err == nil || !strings.Contains(string(result.output), "owns no workers") {
		t.Fatalf("wait --any = %q, %v, want no owned workers error", result.output, result.err)
	}
}
