package core

import (
	"context"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func reportFinal(req worker.Request, input, output int64) {
	req.ObserveRequestUsage(worker.RequestUsage{Tokens: tokens(input, output, 0), HasTokens: true, Final: true})
}

// startCostCorrection runs a writer's first request with a review whose
// findings start one correction round, every turn scripted like the
// correction tests do. Each turn reports the tokens its caller names.
func startCostCorrection(t *testing.T, writerTokens int64) (*correctionFixture, worker.Request) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ctx, stop := context.WithCancel(t.Context())
	s, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); s.WaitForShutdown() })
	f := &correctionFixture{T: t, Service: s, stop: stop, writer: reviewRuntime(), reviewer: reviewRuntime()}
	s.backends.Register(worker.Codex, f.writer)
	s.backends.Register(worker.OpenCode, f.reviewer.withOpenCodeModelChecks())
	f.input = StartInput{
		Repository: initStartupTestRepository(t), Role: writing, Task: "Implement the answer", RunLabel: "Answer rollout",
		Reviewer: ReviewerOptions{Runtime: RuntimeOpenCode, Model: "test/reviewer", CorrectionRounds: 1},
	}
	receipt, err := s.Start(f.input)
	if err != nil {
		t.Fatal(err)
	}
	f.receipt = receipt
	first := f.turn(f.writer)
	f.checkout = first.Checkout
	f.edit("41")
	reportFinal(first, writerTokens, 10)
	f.writer.reply <- "Initial implementation"
	f.original = f.wait(receipt.RequestID)
	f.review = f.turn(f.reviewer)
	return f, first
}

func TestReviewsAndCorrectionRoundsRollUpIntoTheirRequestAndTheRunSum(t *testing.T) {
	f, _ := startCostCorrection(t, 1000)
	reportFinal(f.review, 400, 40)
	fix, fixID := f.fix()
	reportFinal(fix, 600, 60)
	f.edit("42")
	f.writer.reply <- "Corrected the answer."
	corrected := f.wait(fixID)
	second := f.turn(f.reviewer)
	reportFinal(second, 300, 30)
	f.reviewer.reply <- `{"verdict":"clean"}`
	f.wait(corrected.Review.ReviewerRequestID)

	root, err := f.Status(f.original.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if cost := root.Cost; cost == nil || cost.Tokens == nil || cost.Tokens.InputTokens != 1000 {
		t.Fatalf("the writer's own record = %+v, want only its 1000 tokens", cost)
	}
	total := root.CostTotal
	// Codex wrote, OpenCode reviewed: the sum keeps the two runtimes' tokens apart.
	if total == nil || len(total.Units) != 2 || total.Parts != 4 || total.Incomplete ||
		total.Units[0].Runtime != RuntimeCodex || total.Units[0].Tokens.InputTokens != 1600 || total.Units[0].Tokens.OutputTokens != 70 ||
		total.Units[1].Runtime != RuntimeOpenCode || total.Units[1].Tokens.InputTokens != 700 || total.Units[1].Tokens.OutputTokens != 70 {
		t.Fatalf("the writer's sum = %+v, want its own tokens and the correction (1600 in) and both reviews (700 in) apart, over 4 requests", total)
	}
	kinds := map[string]int{}
	for _, included := range total.Includes {
		kinds[included.Kind]++
	}
	if kinds[costKindReview] != 2 || kinds[costKindCorrection] != 1 || len(total.Includes) != 3 {
		t.Fatalf("the sum includes %+v, want two reviews and one correction", total.Includes)
	}

	review, err := f.Status(f.original.Review.ReviewerRequestID)
	if err != nil {
		t.Fatal(err)
	}
	if review.Cost.Tokens.InputTokens != 400 || review.CostTotal != nil {
		t.Fatalf("the review's own record = %+v, total %+v, want its own 400 only", review.Cost, review.CostTotal)
	}
	correction, err := f.Status(fixID)
	if err != nil {
		t.Fatal(err)
	}
	if correction.Cost.Tokens.InputTokens != 600 || correction.CostTotal == nil || len(correction.CostTotal.Units) != 2 || correction.CostTotal.Units[0].Tokens.InputTokens != 600 || correction.CostTotal.Units[1].Tokens.InputTokens != 300 {
		t.Fatalf("the correction round = %+v, total %+v, want its own 600 and its review's 300 apart", correction.Cost, correction.CostTotal)
	}

	// A follow-up request of the same run is a root of its own.
	receipt, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Add a test", NoReview: true}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	followUp := f.turn(f.writer)
	reportFinal(followUp, 50, 5)
	f.writer.reply <- "Added"
	f.wait(receipt.RequestID)

	runs := f.Snapshot().RunCosts
	sum, found := runs["Answer rollout"]
	if !found {
		t.Fatalf("run costs = %+v, want the run's sum", runs)
	}
	if sum.Requests != 2 || sum.Parts != 5 || len(sum.Units) != 2 || sum.Units[0].Tokens.InputTokens != 1650 || sum.Units[1].Tokens.InputTokens != 700 || sum.Incomplete {
		t.Fatalf("run sum = %+v, want the 2 root requests with each review and correction counted once: 1650 codex and 700 opencode in over 5 requests", sum)
	}
}

func TestSumOverRuntimesListsEachUnitAndIsIncompleteWhenAPartReportsNothing(t *testing.T) {
	usd := 0.25
	codexPart := costPart{requestID: "a", record: &CostRecord{Runtime: RuntimeCodex, State: CostMeasured, Tokens: &TokenCounts{InputTokens: 100, OutputTokens: 10}}}
	claudePart := costPart{requestID: "b", record: &CostRecord{
		Runtime: RuntimeClaudeCode, State: CostMeasured, Tokens: &TokenCounts{InputTokens: 200, OutputTokens: 20},
		APIPriceEquivalentUSD: &usd, Billing: worker.BillingAPIKey,
	}}
	silentPart := costPart{requestID: "c"}

	sum := sumCosts([]costPart{codexPart, claudePart})
	if sum.Incomplete || len(sum.Units) != 3 {
		t.Fatalf("sum = %+v, want three units and complete", sum)
	}
	want := []struct {
		kind    string
		runtime Runtime
	}{{costAPIPriceUSD, RuntimeClaudeCode}, {costTokens, RuntimeClaudeCode}, {costTokens, RuntimeCodex}}
	for i, unit := range sum.Units {
		if unit.Kind != want[i].kind || unit.Runtime != want[i].runtime {
			t.Fatalf("unit %d = %+v, want %+v", i, unit, want[i])
		}
	}
	if sum.Units[1].Tokens.InputTokens != 200 || sum.Units[2].Tokens.InputTokens != 100 || *sum.Units[0].USD != 0.25 {
		t.Fatalf("units = %+v, want each runtime's tokens apart and the USD figure apart", sum.Units)
	}

	partial := sumCosts([]costPart{codexPart, claudePart, silentPart})
	if !partial.Incomplete || partial.NotReported != 1 || partial.Parts != 3 || len(partial.Units) != 3 {
		t.Fatalf("sum with a silent part = %+v, want incomplete with the known units", partial)
	}
	if text := partial.summary(); !strings.Contains(text, "incomplete: 1 not reported of 3") || !strings.Contains(text, "API-price equivalent") {
		t.Fatalf("summary = %q", text)
	}
}
