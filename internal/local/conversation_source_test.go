package local

import (
	"net/http"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local/statetest"
)

func TestConversationSourceSurvivesRenameAndStaysOnTheUserSocket(t *testing.T) {
	t.Setenv(stateDirectoryEnv, statetest.PrivateDir(t))
	t.Setenv("BETTER_ORCHESTRATOR_NO_ALERTS", "1")
	service := snapshotHistory(t, 2, 1, 16)
	viewer := &Client{actor: user, http: &http.Client{Transport: handlerTransport{serverFor(service, user).Handler}}}
	coordinatorHandler := serverFor(service, coordinator).Handler
	var previous SnapshotView
	for _, tc := range []struct{ worker, claude, codex, source string }{
		{"worker_00", "first", "", "claude-session"},
		{"worker_01", "", "second", "codex-thread"},
	} {
		t.Setenv("CLAUDE_CODE_SESSION_ID", tc.claude)
		t.Setenv("CODEX_THREAD_ID", tc.codex)
		caller, err := CoordinatorClient()
		if err != nil {
			t.Fatal(err)
		}
		caller.http.Transport = handlerTransport{coordinatorHandler}
		if _, err := caller.ClaimWorker(t.Context(), tc.worker); err != nil {
			t.Fatal(err)
		}
		id := CurrentConversationID()
		if _, err := viewer.RenameConversation(t.Context(), id, "Same title"); err != nil {
			t.Fatal(err)
		}
		view, changed, err := viewer.RefreshSnapshot(t.Context(), previous, "", nil)
		if err != nil || !changed {
			t.Fatalf("missing update: %v", err)
		}
		var owner core.WorkerOwner
		for _, worker := range view.Data.Workers {
			if worker.ID == tc.worker {
				owner = worker.WorkerOwner
			}
		}
		if owner.OwnerSource != tc.source || owner.OwnerLabel != "Same title" || owner.OwnerID != id {
			t.Fatalf("renamed %s: %+v", tc.worker, owner)
		}
		previous = view
		list, err := caller.List(t.Context(), true)
		if err != nil || len(list.Workers) != 2 {
			t.Fatalf("worker list: %v, %d workers", err, len(list.Workers))
		}
		for _, worker := range list.Workers {
			if worker.OwnerID != "" || worker.OwnerSource != "" {
				t.Fatal("owner identity escaped into coordinator listing")
			}
		}
	}
}
