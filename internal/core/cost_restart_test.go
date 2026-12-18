package core

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestRestartedRequestHasItsOwnRecordAndDoesNotRollUp(t *testing.T) {
	t.Parallel()
	f := startRestartFixtureWith(t, writing, restartBackend{runs: make(chan restartRun, 4), usage: func(req worker.Request) {
		if strings.Contains(req.Task, "restarted") {
			reportFinal(req, 40, 4)
			return
		}
		// The first turn reports counts and is canceled by the restart.
		req.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(100, 10, 0), HasTokens: true})
	}}, func(input *StartInput) { input.RunLabel = "Restart run" })
	result, err := f.restart("provider/new")
	if err != nil {
		t.Fatal(err)
	}
	f.nextRun(t)
	if _, err := f.service.Wait(t.Context(), result.RequestID); err != nil {
		t.Fatal(err)
	}

	old, err := f.service.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := f.service.Status(result.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if old.Cost.State != CostPartial || old.Cost.Tokens.InputTokens != 100 || old.CostTotal != nil ||
		fresh.Cost.State != CostMeasured || fresh.Cost.Tokens.InputTokens != 40 || fresh.CostTotal != nil {
		t.Fatalf("old %+v / %+v and restarted %+v / %+v, want each its own record and no sum", old.Cost, old.CostTotal, fresh.Cost, fresh.CostTotal)
	}

	sum := f.service.Snapshot().RunCosts["Restart run"]
	if sum.Requests != 2 || sum.Parts != 2 || !sum.Incomplete || sum.Partial != 1 || sum.Units[0].Tokens.InputTokens != 140 {
		t.Fatalf("run sum = %+v, want both requests as roots, incomplete because the canceled one is partial", sum)
	}
}
