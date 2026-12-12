package integration

import (
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestClosedRunIsDiscoverableByCLIWithItsCostAndReplies(t *testing.T) {
	h := newSessionFixture(t)
	mine := inClaudeConversation(h, deliveryOwnerSession)
	const label = "Release audit"
	const runCost = "run Release audit: codex 320 in (140 cached), 80 out tokens (incomplete: 1 not reported of 3)"
	first := cliJSON[testReceipt](mine, "start", "--repo", h.repo, "--name", "first", "--run", label, "--task", usageTask)
	cliJSON[testRequest](mine, "wait", first.RequestID)
	followup := cliJSON[testReceipt](mine, "submit", "--worker", first.WorkerID, "--task", independent)
	reply := cliJSON[testRequest](mine, "wait", followup.RequestID)
	if reply.Reply == "" {
		t.Fatal("fixture follow-up returned an empty reply before closure")
	}
	second := cliJSON[testReceipt](mine, "start", "--repo", h.repo, "--name", "second", "--run", label, "--task", usageTask)
	cliJSON[testRequest](mine, "wait", second.RequestID)

	assertPS := func(want ...string) string {
		t.Helper()
		out, stderr, err := cliOutput(mine, "ps", "--run", label)
		if err != nil {
			t.Fatalf("ps --run: %v: %s", err, stderr)
		}
		for _, line := range want {
			if !strings.Contains(out, line) {
				t.Errorf("ps --run is missing %q in %q", line, out)
			}
		}
		return out
	}

	cliJSON[core.CloseResult](mine, "close", first.WorkerID)
	assertPS("second", "1 closed worker", runCost)
	cliJSON[core.CloseResult](mine, "close", second.WorkerID)

	checkClosed := func() {
		t.Helper()
		list := cliJSON[core.WorkerList](mine, "list", "--closed", "--run", label)
		if len(list.Workers) != 2 {
			t.Fatalf("closed list = %+v, want both workers", list)
		}
		for i, want := range []struct {
			name string
			ids  []string
		}{
			{"second", []string{second.RequestID}},
			{"first", []string{first.RequestID, followup.RequestID}},
		} {
			w := list.Workers[i]
			if w.Name != want.name || w.RunLabel != label || w.ClosedAt.IsZero() || w.LatestRequestStatus != "completed" ||
				!slices.Equal(w.RequestIDs, want.ids) {
				t.Errorf("closed worker = %+v, want %s with requests %v", w, want.name, want.ids)
			}
		}
		if result := cliJSON[testRequest](mine, "status", followup.RequestID); result.Reply == "" || result.Reply != reply.Reply {
			t.Errorf("status after closure = %+v, want the saved reply %q", result, reply.Reply)
		}
		out := assertPS("2 closed workers with this label", "list --closed --all --run 'Release audit'", runCost)
		if strings.Contains(out, "No workers match") {
			t.Errorf("ps reported no match for a closed run: %s", out)
		}
	}

	checkClosed()
	if got := cliJSON[core.WorkerList](mine, "list", "--all"); len(got.Workers) != 0 {
		t.Errorf("ordinary list shows closed workers: %+v", got)
	}
	if out, stderr, err := cliOutput(mine, "ps"); err != nil || out != "No workers are running.\n" {
		t.Errorf("ordinary ps = %q, %v, %s", out, err, stderr)
	}
	h.crash()
	h.startService()
	checkClosed()
}

func TestClosedWorkersAreScopedToTheCallerThroughCLIAndMCP(t *testing.T) {
	h := newSessionFixture(t)
	mine := inClaudeConversation(h, deliveryOwnerSession)
	other := inClaudeConversation(h, deliveryOtherSession)
	first := cliJSON[testReceipt](mine, "start", "--repo", h.repo, "--run", "Run", "--task", independent)
	second := cliJSON[testReceipt](other, "start", "--repo", h.repo, "--run", "Run", "--task", independent)
	cliJSON[testRequest](mine, "wait", first.RequestID)
	cliJSON[testRequest](other, "wait", second.RequestID)
	cliJSON[core.CloseResult](mine, "close", first.WorkerID)
	cliJSON[core.CloseResult](other, "close", second.WorkerID)

	requireWorkers(t, "list --closed", cliJSON[core.WorkerList](mine, "list", "--closed"), first.WorkerID)
	requireWorkers(t, "list --closed --all", cliJSON[core.WorkerList](mine, "list", "--closed", "--all"), second.WorkerID, first.WorkerID)

	session := connectSession(mine, "Caller", "--shared")
	requireWorkers(t, "list_workers closed", mcpJSON[core.WorkerList](h, session, "list_workers",
		map[string]any{"closed": true, "run_label": "Run"}), first.WorkerID)
	requireWorkers(t, "list_workers closed and all", mcpJSON[core.WorkerList](h, session, "list_workers",
		map[string]any{"closed": true, "all": true}), second.WorkerID, first.WorkerID)
	requireWorkers(t, "list_workers closed with a different label", mcpJSON[core.WorkerList](h, session, "list_workers",
		map[string]any{"closed": true, "run_label": "Different run"}))
	requireWorkers(t, "ordinary list_workers", mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}))
}
