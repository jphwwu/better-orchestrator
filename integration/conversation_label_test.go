package integration

import (
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func listedLabels(t *testing.T, h *harness) map[string]string {
	t.Helper()
	labels := map[string]string{}
	for _, worker := range cliJSON[core.WorkerList](h, "list", "--all").Workers {
		labels[worker.ID] = worker.OwnerLabel
	}

	return labels
}

func TestConversationLabelThroughCLIAndMCPAcrossARestart(t *testing.T) {
	h := newSessionFixture(t)
	mine := inClaudeConversation(h, deliveryOwnerSession)
	other := inClaudeConversation(h, deliveryOtherSession)

	first := cliJSON[testReceipt](mine, "start", "--repo", h.repo, "--task", independent,
		"--conversation-label", "Release audit")
	foreign := cliJSON[testReceipt](other, "start", "--repo", h.repo, "--task", independent)
	foreignLabel := listedLabels(t, h)[foreign.WorkerID]
	if foreignLabel == "" || foreignLabel == "Release audit" {
		t.Fatalf("another conversation's label = %q", foreignLabel)
	}

	// Without the option, as an older CLI, the label stays.
	second := cliJSON[testReceipt](mine, "start", "--repo", h.repo, "--task", independent)

	// A start that a crash interrupts fails by design, so the crash waits
	// until every worker has left startup; the list shows starting ones as queued.
	pollUntil(t, func() bool {
		workers := cliJSON[core.WorkerList](h, "list", "--all").Workers
		starting := slices.ContainsFunc(workers, func(worker core.Worker) bool { return worker.Status == "queued" })
		return len(workers) == 3 && !starting
	})
	h.crash()
	h.startService()

	labels := listedLabels(t, h)
	if labels[first.WorkerID] != "Release audit" || labels[second.WorkerID] != "Release audit" || labels[foreign.WorkerID] != foreignLabel {
		t.Fatalf("labels after a restart = %v", labels)
	}

	// Set again through MCP submit_request: old workers follow.
	session := connectSession(mine, "Caller", "--shared")
	mcpJSON[testReceipt](h, session, "submit_request", map[string]any{
		"worker_id": first.WorkerID, "task": independent, "conversation_label": "Ticket 03",
	})
	labels = listedLabels(t, h)
	if labels[first.WorkerID] != "Ticket 03" || labels[second.WorkerID] != "Ticket 03" || labels[foreign.WorkerID] != foreignLabel {
		t.Fatalf("labels after setting again = %v", labels)
	}
}
