package core

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCoordinatorResultCarriesTheCostRecordAndTheSum(t *testing.T) {
	t.Parallel()
	f, _ := startCostCorrection(t, 1000)
	reportFinal(f.review, 400, 40)
	f.reviewer.reply <- `{"verdict":"clean"}`
	f.wait(f.original.Review.ReviewerRequestID)

	status, err := f.Status(f.original.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	result := status.CoordinatorResult(false)
	if result.Cost == nil || result.Cost.Tokens.InputTokens != 1000 || result.CostTotal == nil || len(result.CostTotal.Includes) != 1 || result.CostTotal.Includes[0].Kind != costKindReview {
		t.Fatalf("coordinator result cost = %+v, total %+v", result.Cost, result.CostTotal)
	}
}

func TestListWorkersShowsTheLatestRequestsCostRecord(t *testing.T) {
	t.Parallel()
	backend := &costBackend{script: func(prompt int, req worker.Request) (string, error) {
		if prompt == 1 {
			reportFinal(req, 1000, 10)
		}
		return "done", nil
	}}
	service, _ := newCostService(t, t.TempDir(), backend)
	first := startCostWorker(t, service)
	if _, err := service.Wait(t.Context(), first.RequestID); err != nil {
		t.Fatal(err)
	}

	list := service.List().Workers
	if len(list) != 1 || list[0].LatestRequestCost == nil || list[0].LatestRequestCost.Tokens == nil || list[0].LatestRequestCost.Tokens.InputTokens != 1000 {
		t.Fatalf("workers = %+v, want the first request's record", list)
	}

	// The second request reports nothing: the list shows that, not the first's tokens.
	submitAndWait(t, service, first.WorkerID, "Second request")
	list = service.List().Workers
	if cost := list[0].LatestRequestCost; cost == nil || cost.State != CostNotReported || cost.Tokens != nil {
		t.Fatalf("latest request cost = %+v, want not reported", cost)
	}
	if usage := list[0].Usage; usage != nil && usage.Total.InputTokens != 0 {
		t.Fatalf("the worker's usage total %+v changed: request records never feed it", usage)
	}
}
