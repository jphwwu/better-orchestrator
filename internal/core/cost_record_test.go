package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCanceledRequestWithoutFinalTotalsIsPartialOrNotReportedNeverZero(t *testing.T) {
	t.Parallel()
	arrived, firstRunning := make(chan struct{}), make(chan struct{})
	backend := &costBackend{script: func(prompt int, req worker.Request) (string, error) {
		if prompt == 1 {
			close(firstRunning)
		}
		if prompt == 2 {
			req.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(500, 5, 100), HasTokens: true})
			close(arrived)
		}
		if prompt == 1 || prompt == 2 {
			<-req.Cancel.Done()
		}
		return "partial", nil
	}}
	service, _ := newCostService(t, t.TempDir(), backend)

	silent := startCostWorker(t, service)
	<-firstRunning
	if _, err := service.Cancel(silent.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	outcome, err := service.Wait(t.Context(), silent.RequestID)
	if err != nil || outcome.Status != canceled {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	if cost := outcome.Cost; cost == nil || cost.State != CostNotReported || cost.Tokens != nil || cost.Summary != "not reported" {
		t.Fatalf("cost of a canceled request that reported nothing = %+v, want not reported without a token count", cost)
	}

	receipt, err := service.Submit(SubmitInput{WorkerID: silent.WorkerID, Task: "Second"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	<-arrived
	if _, err := service.Cancel(silent.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	outcome, err = service.Wait(t.Context(), receipt.RequestID)
	if err != nil || outcome.Status != canceled {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	if cost := outcome.Cost; cost == nil || cost.State != CostPartial || cost.Tokens == nil || cost.Tokens.InputTokens != 500 || cost.Tokens.CachedInputTokens != 100 {
		t.Fatalf("cost of a canceled request with some counts = %+v, want partial with what arrived", cost)
	}
}

func TestClaudeCodeCostIsLabeledAPIPriceEquivalentNextToTheBilling(t *testing.T) {
	t.Parallel()
	usd := 0.4213
	backend := &costBackend{script: func(_ int, req worker.Request) (string, error) {
		req.ObserveRequestUsage(worker.RequestUsage{
			Tokens: tokens(1200, 80, 900), HasTokens: true, APIPriceUSD: &usd, Billing: worker.BillingSubscription, Final: true,
		})
		return "done", nil
	}}
	service, _ := newCostService(t, t.TempDir(), backend)
	receipt := startCostWorker(t, service)
	outcome, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}

	cost := outcome.Cost
	if cost == nil || cost.State != CostMeasured || cost.APIPriceEquivalentUSD == nil || *cost.APIPriceEquivalentUSD != usd || cost.Billing != "subscription" {
		t.Fatalf("cost = %+v, want the USD figure with the subscription billing", cost)
	}
	// Only the tokens are measured; the dollar figure is its own labeled part.
	want := "tokens (measured): 1,200 in (900 cached), 80 out · $0.4213 API-price equivalent (subscription)"
	if cost.Summary != want {
		t.Fatalf("summary = %q, want %q", cost.Summary, want)
	}
	if strings.HasPrefix(cost.Summary, "measured") || strings.Contains(cost.Summary, "measured cost") {
		t.Fatalf("summary %q shows the dollar amount as measured", cost.Summary)
	}
}

func TestLateUsageAfterTheRequestEndedIsAddedAndStored(t *testing.T) {
	t.Parallel()
	var late func(worker.RequestUsage)
	backend := &costBackend{script: func(_ int, req worker.Request) (string, error) {
		late = req.ObserveRequestUsage
		req.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(100, 10, 0), HasTokens: true})
		req.ObserveRequestUsage(worker.RequestUsage{Final: true})
		return "done", nil
	}}
	stateDir := t.TempDir()
	service, shutdown := newCostService(t, stateDir, backend)
	receipt := startCostWorker(t, service)
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	late(worker.RequestUsage{Tokens: tokens(40, 4, 0), HasTokens: true})
	status, err := service.Status(receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if cost := status.Cost; cost == nil || cost.State != CostMeasured || cost.Tokens.InputTokens != 140 || cost.Tokens.OutputTokens != 14 {
		t.Fatalf("cost after the late update = %+v, want measured 140 in / 14 out", cost)
	}

	shutdown()
	restarted, _ := newCostService(t, stateDir, backend)
	status, err = restarted.Status(receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if cost := status.Cost; cost == nil || cost.State != CostMeasured || cost.Tokens.InputTokens != 140 {
		t.Fatalf("cost after a service restart = %+v, want the stored record", cost)
	}
}

func TestRequestRecordOfAnOlderBuildLoadsAndShowsNotReported(t *testing.T) {
	t.Parallel()
	backend := &costBackend{script: func(_ int, req worker.Request) (string, error) {
		req.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(7, 3, 0), HasTokens: true, Final: true})
		return "done", nil
	}}
	stateDir := t.TempDir()
	service, shutdown := newCostService(t, stateDir, backend)
	receipt := startCostWorker(t, service)
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}
	shutdown()

	// An older build never wrote the field.
	file := filepath.Join(stateDir, receipt.RequestID+".json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	request := record["request"].(map[string]any)
	if _, found := request["cost"]; !found {
		t.Fatalf("record %v has no cost to remove", request)
	}
	delete(request, "cost")
	data, _ = json.Marshal(record)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}

	restarted, _ := newCostService(t, stateDir, backend)
	status, err := restarted.Status(receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if cost := status.Cost; cost == nil || cost.State != CostNotReported || cost.Tokens != nil {
		t.Fatalf("cost of a record without one = %+v, want not reported", cost)
	}
}

func TestADollarFigureWithoutTokensIsNeverLabeledMeasured(t *testing.T) {
	t.Parallel()
	usd := 0.3
	view := costView(&CostRecord{State: CostMeasured, Runtime: RuntimeClaudeCode, APIPriceEquivalentUSD: &usd, Billing: worker.BillingAPIKey})

	if want := "$0.3000 API-price equivalent (API key)"; view.Summary != want {
		t.Fatalf("summary = %q, want %q", view.Summary, want)
	}
}
