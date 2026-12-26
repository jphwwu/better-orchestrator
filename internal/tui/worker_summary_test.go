package tui

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// summaryWorker adds a worker with one request to data and returns it.
func summaryWorker(data *core.Snapshot, id, status string, request core.Request) core.Worker {
	request.Receipt = core.Receipt{WorkerID: id, RequestID: "request-" + id}
	data.Requests[request.RequestID] = request
	worker := core.Worker{ID: id, Status: status, WorkerIdentity: core.WorkerIdentity{Name: id},
		LatestRequestID: request.RequestID, RequestIDs: []string{request.RequestID}}
	data.Workers = append(data.Workers, worker)

	return worker
}

func TestSummarizeWorkerTakesTheStateFromTheOneClassifier(t *testing.T) {
	data := core.Snapshot{Requests: map[string]core.Request{}}
	needs := summaryWorker(&data, "needs", "awaiting approval", core.Request{Status: "working", StartedAt: cardNow.Add(-2 * time.Minute),
		Approvals: []core.Approval{{ID: "approval", State: "pending", RequestedAt: cardNow.Add(-time.Minute)}}})
	asks := summaryWorker(&data, "asks", "awaiting answer", core.Request{Status: "working",
		Questions: []core.Question{{ID: "question", State: "pending", RequestedAt: cardNow}}})
	both := summaryWorker(&data, "both", "working", core.Request{Status: "working", StartedAt: cardNow.Add(-time.Second),
		Approvals: []core.Approval{{ID: "approval", State: "pending", RequestedAt: cardNow}},
		Questions: []core.Question{{ID: "question", State: "pending", RequestedAt: cardNow}}})
	works := summaryWorker(&data, "works", "working", core.Request{Status: "working", StartedAt: cardNow.Add(-41 * time.Second)})
	failed := summaryWorker(&data, "failed", "ready", core.Request{Status: "failed", Error: "boom", ResultRead: true})
	unread := summaryWorker(&data, "unread", "ready", core.Request{Status: "completed", Reply: "Done."})
	ready := summaryWorker(&data, "ready", "ready", core.Request{Status: "completed", Reply: "Done.", ResultRead: true})
	works.Runtime, works.EffectiveModel = core.RuntimeOpenCode, "go/minimax-m4"

	for _, want := range []struct {
		worker                      core.Worker
		glyph, word, needs, elapsed string
	}{
		{needs, "◉", "awaiting approval", "approval", "2:00"},
		{asks, "◉", "awaiting answer", "question", ""},
		{both, "◉", "needs you", "both", "0:01"},
		{works, "●", "working", "", "0:41"},
		{failed, "✕", "failed", "", ""},
		{unread, "◐", "ready, unread", "", ""},
		{ready, "○", "ready, read", "", ""},
	} {
		got := SummarizeWorker(data, want.worker, cardNow)
		if got.Glyph != want.glyph || got.Word != want.word || got.Needs != want.needs || got.Elapsed != want.elapsed {
			t.Errorf("%s: summary = %+v, want %s %s, needs %q, elapsed %q", want.worker.ID, got, want.glyph, want.word, want.needs, want.elapsed)
		}
	}

	summary := SummarizeWorker(data, works, cardNow)
	if summary.Runtime != "OpenCode" || summary.Model != "go/minimax-m4" {
		t.Errorf("runtime and model = %q and %q, want OpenCode and go/minimax-m4", summary.Runtime, summary.Model)
	}
	if summary.Color == nil {
		t.Error("the summary has no color for the state")
	}
}

func TestScopedWorkersKeepsTheReviewerWithItsWriterAndHidesIdleWorkers(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alpha, beta := newRepository(t, root, "alpha"), newRepository(t, root, "beta")
	scope, err := local.ResolveRepositoryScope(alpha)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	data := core.Snapshot{
		Workers: []core.Worker{
			{ID: "writer", Repository: alpha, Status: "working", RequestIDs: []string{"r1"}},
			{ID: "elsewhere", Repository: beta, Status: "working"},
			{ID: "leftover", Repository: alpha, Status: "ready", RequestIDs: []string{"r-old"}},
			{ID: "reviewer", Repository: t.TempDir(), Status: "working", ReviewOf: "r1"},
		},
		Requests: map[string]core.Request{
			"r1":    {Receipt: core.Receipt{WorkerID: "writer", RequestID: "r1"}, Status: "working", StartedAt: now.Add(-time.Minute)},
			"r-old": {Status: "completed", FinishedAt: now.Add(-idleLimit - time.Hour)},
		},
	}

	ids := func(workers []core.Worker) []string {
		var ids []string
		for _, worker := range workers {
			ids = append(ids, worker.ID)
		}
		return ids
	}

	workers, hidden := ScopedWorkers(data, &scope, now)
	if got := ids(workers); !slices.Equal(got, []string{"writer", "reviewer"}) {
		t.Errorf("the scoped workers are %v, want the repository's worker and its reviewer", got)
	}
	if hidden != 1 {
		t.Errorf("%d idle workers of earlier runs are hidden, want 1", hidden)
	}

	workers, hidden = ScopedWorkers(data, nil, now)
	if got := ids(workers); !slices.Equal(got, []string{"writer", "elsewhere", "leftover", "reviewer"}) {
		t.Errorf("the unscoped workers are %v, want every worker", got)
	}
	if hidden != 0 {
		t.Errorf("an unscoped view hides %d workers", hidden)
	}
}

func TestOneLineCleansUntrustedText(t *testing.T) {
	if got := OneLine("  night\x1b[31m run\n07 "); got != "night run 07" {
		t.Errorf("OneLine = %q, want %q", got, "night run 07")
	}
}

func TestCheckWarningFollowsLatestResult(t *testing.T) {
	data := core.Snapshot{Requests: map[string]core.Request{}}
	w := summaryWorker(&data, "writer", "ready", core.Request{Status: "completed", Check: &core.CheckRun{Status: "failed"}, ResultRead: true})
	if got := SummarizeWorker(data, w, cardNow); got.Word != "check failed · ready, read" {
		t.Fatalf("missing check warning: %+v", got)
	}
	w.RequestIDs = append(w.RequestIDs, "next")
	w.LatestRequestID = "next"
	data.Requests["next"] = core.Request{Status: "completed", Check: &core.CheckRun{Status: "passed"}, ResultRead: true}
	if got := SummarizeWorker(data, w, cardNow); got.Word != "ready, read" {
		t.Fatalf("stale warning: %+v", got)
	}
}
