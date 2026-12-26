package core

import (
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerOverviewSelectsRunCostGroupsByMemberLabel(t *testing.T) {
	service := newService(t.Context(), t.TempDir(), "", "")
	budget := &RunBudget{RunID: "shared-budget", LimitNanoAIU: 100, ReserveNanoAIU: 10}
	for _, entry := range []struct {
		id, label, owner string
		closed           bool
		budget           *RunBudget
		tokens           int64
	}{
		{"first", "Original", "mine", false, budget, 10},
		{"archived", "Renamed", "mine", true, budget, 20},
		{"open", "Open alias", "mine", false, budget, 30},
		{"other", "Renamed", "other", false, nil, 100},
	} {
		w := Worker{ID: entry.id, WorkerIdentity: WorkerIdentity{RunLabel: entry.label},
			WorkerOwner: WorkerOwner{OwnerID: entry.owner}, Closed: entry.closed, RunBudget: entry.budget,
			RequestIDs: []string{entry.id}}
		service.workers = append(service.workers, &workerRun{worker: w})
		service.requests[entry.id] = &requestRun{request: Request{
			Receipt: Receipt{RequestID: entry.id, WorkerID: w.ID},
			Cost:    &CostRecord{State: CostMeasured, Runtime: RuntimeCodex, Tokens: &TokenCounts{InputTokens: entry.tokens}},
		}}
	}
	own := service.workers[0].worker.costGroup()
	other := service.workers[3].worker.costGroup()
	for label, want := range map[string]map[string]string{
		"Renamed":    {own: "codex 60 in, 0 out tokens", other: "codex 100 in, 0 out tokens"},
		"Open alias": {own: "codex 60 in, 0 out tokens"},
	} {
		if got := service.WorkerOverview(label).RunGroups; !maps.Equal(got, want) {
			t.Errorf("overview of %q has totals %v, want %v", label, got, want)
		}
	}
}

func TestParallelWorkerOverviewsPreserveTUIEvents(t *testing.T) {
	fixture := startStallFixture(t, 0, 0)
	fixture.do(func(req worker.Request) { req.PromptSent() })
	service := fixture.service
	id, workerID := fixture.receipt.RequestID, fixture.receipt.WorkerID
	key := TUIToolKey{RequestID: id, TurnID: "turn", ItemID: "tool"}
	query := TUISnapshotQuery{WorkerID: workerID, Outputs: map[TUIToolKey]string{key: ""}}
	initial := service.TUISnapshot(query)
	if initial == nil {
		t.Fatal("initial TUI snapshot was empty")
	}
	query.Since, query.DetailsSince = initial.Revision, initial.Revision

	var inspections sync.WaitGroup
	ready, stop := make(chan struct{}, 2), make(chan struct{})
	defer func() {
		close(stop)
		inspections.Wait()
	}()
	for range 2 {
		inspections.Go(func() {
			service.WorkerOverview("")
			ready <- struct{}{}
			for {
				select {
				case <-stop:
					return
				default:
					service.WorkerOverview("")
				}
			}
		})
	}
	<-ready
	<-ready
	fixture.do(func(req worker.Request) {
		req.ObserveReply("streamed reply")
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "tool", Kind: "exec", Delta: "streamed output"})
		req.Approvals.Pending("approval", runtime.Operation{Kind: "command", Command: "private command"}, func(runtime.Decision) error { return nil })
	})
	update := service.TUISnapshot(query)
	if update == nil || update.Replies[id] != "streamed reply" ||
		len(update.Requests[id].Approvals) != 1 || update.Requests[id].Approvals[0].Operation.Command != "private command" ||
		len(update.Outputs) != 1 || update.Outputs[0].TUIToolKey != key || update.Outputs[0].Text != "streamed output" {
		t.Fatalf("TUI missed reply, output or approval after parallel inspections: %+v", update)
	}
	view := service.WorkerOverview("")
	data := view.Snapshot()
	if len(data.Workers) != 1 || data.Workers[0].Status != "awaiting approval" ||
		len(data.Requests[id].Approvals) != 1 || data.Requests[id].Approvals[0].State != "pending" ||
		data.Requests[id].StartedAt.IsZero() {
		t.Fatalf("overview lost the active request or pending approval: %+v", view)
	}
	wire, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private command", "streamed reply", "streamed output"} {
		if strings.Contains(string(wire), private) {
			t.Errorf("overview exposed %q: %s", private, wire)
		}
	}
}

func TestWorkerOverviewIncludesStallSilenceAndCredits(t *testing.T) {
	service := newService(t.Context(), t.TempDir(), "", "")
	const id = "request"
	now := time.Now()
	credits := int64(worker.NanoAIUPerCredit)
	active := &requestRun{
		request: Request{Receipt: Receipt{RequestID: id, WorkerID: "worker"}, Status: working, StartedAt: now.Add(-time.Hour),
			Cost: &CostRecord{Credits: &worker.Credits{NanoAIU: &credits, State: worker.CreditsExact, Measured: true}}},
		watching: true, silent: true, stalled: true, lastEvent: now.Add(-4 * time.Minute), stalledAt: now, cancelContext: t.Context(),
	}
	service.requests[id] = active
	service.workers = []*workerRun{{
		worker: Worker{ID: "worker", Status: working, LatestRequestID: id, RequestIDs: []string{id}},
		active: active,
	}}

	row := service.WorkerOverview("").Snapshot().Workers[0]
	if row.Stalled == nil || row.Stalled.Seconds < 240 || row.LatestRequestCost == nil ||
		row.LatestRequestCost.Credits == nil || row.LatestRequestCost.Credits.Summary() != "1 credits (measured)" {
		t.Fatalf("stalled worker overview = %+v", row)
	}
	active.stalled = false
	row = service.WorkerOverview("").Snapshot().Workers[0]
	if row.Stalled != nil || row.ModelSilence == nil || row.ModelSilence.Seconds < 240 {
		t.Fatalf("silent worker overview = %+v", row)
	}
}
