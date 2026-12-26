package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestPSOverviewMatchesFullSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	state := psStateDirectory(t)
	repo := psRepository(t, "overview")
	scope, err := local.ResolveRepositoryScope(repo)
	if err != nil {
		t.Fatal(err)
	}
	const run = "Release audit"
	for _, row := range []struct {
		name, owner, repository, reviewOf, status string
		finished                                  time.Time
		closed                                    bool
	}{
		{"writer", "mine", repo, "", "completed", psNow, false},
		{"reviewer", "mine", t.TempDir(), "request_writer", "failed", psNow, false},
		{"older", "mine", repo, "", "completed", psNow.Add(-13 * time.Hour), false},
		{"archive", "mine", repo, "", "completed", psNow, true},
		{"other", "other", repo, "", "completed", psNow, false},
	} {
		w := core.Worker{
			ID: "worker_" + row.name, Role: "read-only", Repository: row.repository,
			WorkerIdentity: core.WorkerIdentity{Name: row.name, RunLabel: run},
			ReviewOf:       row.reviewOf, Closed: row.closed, Runtime: core.RuntimeCodex,
		}
		r := core.Request{
			Receipt: core.Receipt{RequestID: "request_" + row.name, WorkerID: w.ID},
			Status:  row.status, Sequence: 1, Sender: core.Coordinator, FinishedAt: row.finished,
			Task: "private task", Reply: "private reply",
			Cost: &core.CostRecord{State: core.CostMeasured, Runtime: core.RuntimeCodex, Tokens: &core.TokenCounts{InputTokens: 10, OutputTokens: 2}},
		}
		if row.name == "writer" {
			r.Check = &core.CheckRun{Status: "failed", Error: "private error",
				Commands: []core.CheckCommandResult{{Command: "private command", Output: "private output"}}}
		}
		record, err := json.Marshal(struct {
			Worker  core.Worker  `json:"worker"`
			Request core.Request `json:"request"`
			OwnerID string       `json:"worker_owner"`
		}{w, r, row.owner})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state, r.RequestID+".json"), record, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	service, err := core.NewService(ctx, state, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})
	for _, tc := range []struct {
		name   string
		scope  *local.RepositoryScope
		filter psFilter
	}{
		{"all", nil, psFilter{}},
		{"scope", &scope, psFilter{}},
		{"run", nil, psFilter{runLabel: run}},
		{"mine with scope and run", &scope, psFilter{mine: true, ownerID: "mine", runLabel: run}},
		{"other conversation", &scope, psFilter{mine: true, ownerID: "other", runLabel: run}},
		{"no matches", nil, psFilter{runLabel: "Unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var full, compact psReport
			full.addSnapshot(service.SnapshotForRun(tc.filter.runLabel), tc.scope, tc.filter, psNow)
			encoded, err := json.Marshal(service.WorkerOverview(tc.filter.runLabel))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), "private ") {
				t.Fatalf("overview includes a private history field: %s", encoded)
			}
			var decoded core.WorkerOverview
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			compact.addSnapshot(decoded.Snapshot(), tc.scope, tc.filter, psNow)
			if !reflect.DeepEqual(compact, full) {
				t.Fatalf("overview = %+v, full snapshot = %+v", compact, full)
			}
			if tc.filter.mine && tc.filter.ownerID == "mine" {
				if len(compact.rows) != 2 || compact.hidden != 1 || compact.closed != 1 ||
					!strings.Contains(compact.rows[0].state+" "+compact.rows[1].state, "check failed") {
					t.Fatalf("fixture didn't exercise scoped reviewer, idle or archived worker and check hints: %+v", compact)
				}
				if len(compact.runs) != 1 || compact.runs[0].cost != "codex 40 in, 8 out tokens" {
					t.Fatalf("filtered run cost = %+v, want the whole run", compact.runs)
				}
			}
		})
	}
}

func TestPSRunCostDoesNotAttributeLegacyTotalsToTheWrongOwner(t *testing.T) {
	worker := func(label, owner, group string) core.Worker {
		return core.Worker{WorkerIdentity: core.WorkerIdentity{RunLabel: label},
			WorkerOwner: core.WorkerOwner{OwnerID: owner}, RunCostGroup: group}
	}
	const total = "codex 100 in, 2 out tokens"
	const ambiguous = "not attributable to this conversation"
	const label = "Release"
	for _, tc := range []struct {
		name   string
		worker core.Worker
		closed []core.Worker
		filter psFilter
		want   string
	}{
		{"shared legacy aggregate", worker(label, "mine", ""), []core.Worker{worker(label, "other", "")}, psFilter{runLabel: label}, total},
		{"single owner", worker(label, "mine", ""), []core.Worker{worker(label, "mine", "")}, psFilter{mine: true, ownerID: "mine", runLabel: label}, total},
		{"mixed owners", worker(label, "mine", ""), []core.Worker{worker(label, "other", "")}, psFilter{mine: true, ownerID: "mine", runLabel: label}, ambiguous},
		{"unknown archives", worker(label, "mine", ""), nil, psFilter{mine: true, ownerID: "mine"}, ambiguous},
		{"missing modern group", worker(label, "mine", "mine-group"), nil, psFilter{mine: true, ownerID: "mine", runLabel: label}, "not reported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := core.Snapshot{Workers: []core.Worker{tc.worker}, ClosedWorkers: tc.closed,
				RunCosts: map[string]core.CostSum{label: {Summary: total}}}
			var report psReport
			report.addSnapshot(snapshot.WorkerOverview().Snapshot(), nil, tc.filter, psNow)
			if len(report.runs) != 1 || report.runs[0].cost != tc.want {
				t.Fatalf("run costs = %+v, want %q", report.runs, tc.want)
			}
		})
	}
}
