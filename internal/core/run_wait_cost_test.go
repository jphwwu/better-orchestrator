package core

import (
	"strings"
	"testing"
)

// setCost gives a request of the run fixture a cost record.
func (f *runFixture) setCost(requestID string, input, output int64, usd float64) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	run := f.requests[requestID]
	if run == nil {
		f.t.Fatalf("no request %s", requestID)
	}

	tokens := TokenCounts{TotalTokens: input + output, InputTokens: input, OutputTokens: output}
	run.request.Cost = &CostRecord{State: CostMeasured, Runtime: RuntimeClaudeCode, Tokens: &tokens,
		APIPriceEquivalentUSD: &usd, Billing: "subscription"}
}

func TestACompactEntryCarriesTheCostSummaryOfItsRequest(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_writer", bundleOwner, runLabel)
	f.finishNow("worker_writer", "request_writer")
	f.setCost("request_writer", 1200, 80, 0.4213)
	f.addWorker("worker_silent", bundleOwner, runLabel)
	f.finishNow("worker_silent", "request_silent")

	bundle := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))

	costs := map[string]string{}
	for _, entry := range bundle.Entries {
		costs[entry.RequestID] = entry.Cost
	}
	if want := "tokens (measured): 1,200 in, 80 out · $0.4213 API-price equivalent (subscription)"; costs["request_writer"] != want {
		t.Fatalf("writer entry cost = %q, want %q", costs["request_writer"], want)
	}
	if costs["request_silent"] != "not reported" {
		t.Fatalf("entry of a request that reported nothing = %q, want not reported", costs["request_silent"])
	}
}

func TestAWritersEntryShowsTheSumWithTheReviewInsideIt(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_writer", bundleOwner, runLabel)
	f.finishNow("worker_writer", "request_writer")
	reviewer := f.addWorker("worker_reviewer", bundleOwner, runLabel)
	f.mu.Lock()
	reviewer.worker.ReviewOf = "request_writer"
	reviewer.worker.Closed = true
	f.mu.Unlock()
	f.finishNow("worker_reviewer", "request_review")
	f.mu.Lock()
	f.requests["request_review"].request.Review = &Review{WriterRequestID: "request_writer", Status: reviewClean}
	f.requests["request_writer"].request.Review = &Review{
		WriterRequestID: "request_writer", Status: reviewClean, Reviewers: []ReviewerResult{{RequestID: "request_review"}},
	}
	f.mu.Unlock()
	f.setCost("request_writer", 1000, 100, 0.5)
	f.setCost("request_review", 400, 40, 0.1)

	bundle := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true}))

	requireRunBundle(t, bundle, WokeForQuiescent, "request_writer")
	cost := bundle.Entries[0].Cost
	for _, want := range []string{"1,400 in, 140 out", "$0.6000 API-price equivalent"} {
		if !strings.Contains(cost, want) {
			t.Errorf("entry cost = %q, want the sum with the review (%q)", cost, want)
		}
	}
}

func TestAnUpdateEntryOfAReviewCarriesTheReviewsOwnCost(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.addWorker("worker_writer", bundleOwner, runLabel)
	f.finishNow("worker_writer", "request_writer")
	reviewer := f.addWorker("worker_reviewer", bundleOwner, runLabel)
	f.mu.Lock()
	reviewer.worker.ReviewOf = "request_writer"
	f.requests["request_writer"].request.Review = &Review{WriterRequestID: "request_writer", Status: reviewPending}
	f.mu.Unlock()
	review := f.work("worker_reviewer", "request_review")
	early := f.returned(f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel}))
	f.mu.Lock()
	review.request.Review = &Review{WriterRequestID: "request_writer", Status: reviewClean}
	f.requests["request_writer"].request.Review.Status = reviewClean
	reviewer.worker.Closed = true
	f.mu.Unlock()
	f.setCost("request_review", 400, 40, 0.1)

	waiting := f.waitRun(bundleOwner, RunWaitInput{RunLabel: runLabel, UntilQuiescent: true, Ack: early.BundleID})
	f.end("worker_reviewer", completed)
	update := f.returned(waiting).Entries[0]

	if update.UpdateOf != "request_writer" || !strings.Contains(update.Cost, "400 in, 40 out") {
		t.Fatalf("update entry = %+v, want the review's own cost", update)
	}
}
