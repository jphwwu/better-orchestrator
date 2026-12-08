package integration

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func workerIDs(list core.WorkerList) []string {
	ids := make([]string, 0, len(list.Workers))
	for _, worker := range list.Workers {
		ids = append(ids, worker.ID)
	}
	return ids
}

func requireWorkers(t *testing.T, where string, list core.WorkerList, want ...string) {
	t.Helper()
	got := workerIDs(list)
	if len(got) != len(want) {
		t.Fatalf("%s lists %v, want %v", where, got, want)
	}
	for index, id := range want {
		if got[index] != id {
			t.Fatalf("%s lists %v, want %v", where, got, want)
		}
	}
	for _, worker := range list.Workers {
		if worker.OwnerLabel == "" || worker.OwnerID != "" {
			t.Fatalf("%s shows owner label %q and owner ID %q, want a label and no ID", where, worker.OwnerLabel, worker.OwnerID)
		}
	}
}

func TestListWorkersShowsOnlyTheCallersWorkersUnlessAllIsSet(t *testing.T) {
	h := newSessionFixture(t)
	mine := inClaudeConversation(h, deliveryOwnerSession)
	other := inClaudeConversation(h, deliveryOtherSession)
	first := cliJSON[testReceipt](mine, "start", "--repo", h.repo, "--task", independent)
	second := cliJSON[testReceipt](other, "start", "--repo", h.repo, "--task", independent)
	cliJSON[core.Request](mine, "wait", first.RequestID)
	cliJSON[core.Request](other, "wait", second.RequestID)

	requireWorkers(t, "list", cliJSON[core.WorkerList](mine, "list"), first.WorkerID)
	requireWorkers(t, "other list", cliJSON[core.WorkerList](other, "list"), second.WorkerID)

	both := cliJSON[core.WorkerList](mine, "list", "--all")
	if len(both.Workers) != 2 {
		t.Fatalf("list --all = %v, want both workers", workerIDs(both))
	}

	session := connectSession(mine, "Caller", "--shared")
	requireWorkers(t, "list_workers", mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}), first.WorkerID)
	all := mcpJSON[core.WorkerList](h, session, "list_workers", map[string]bool{"all": true})
	if len(all.Workers) != 2 {
		t.Fatalf("list_workers with all = %v, want both workers", workerIDs(all))
	}
}
