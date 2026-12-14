package tui

import (
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestStalledWorkerReadsStalledInEveryStateWordAndWorkingAgainAfterNewOutput(t *testing.T) {
	data := core.Snapshot{Requests: map[string]core.Request{}}
	worker := summaryWorker(&data, "stalls", "working", core.Request{Status: "working", StartedAt: cardNow.Add(-15 * time.Minute)})
	worker.Stalled = &core.Stall{Since: cardNow.Add(-5 * time.Minute), Seconds: 900, LimitSeconds: 600}

	summary := SummarizeWorker(data, worker, cardNow)
	if summary.Word != "stalled" || summary.Glyph != stateWorking.glyph() || summary.Silence != "15 min" {
		t.Fatalf("summary of a stalled worker = %q %q silent %q, want ● stalled silent 15 min", summary.Glyph, summary.Word, summary.Silence)
	}
	if word := stateWord(data, worker, stateWorking); word != "stalled" {
		t.Fatalf("card state word = %q, want stalled", word)
	}

	worker.Stalled = nil
	summary = SummarizeWorker(data, worker, cardNow)
	if summary.Word != "working" || summary.Silence != "" {
		t.Fatalf("summary after new output = %q silent %q, want working", summary.Word, summary.Silence)
	}
}

func TestWorkingWorkerBelowItsStallLimitShowsItsSilenceInTheSummary(t *testing.T) {
	data := core.Snapshot{Requests: map[string]core.Request{}}
	worker := summaryWorker(&data, "silent", "working", core.Request{Status: "working", StartedAt: cardNow.Add(-5 * time.Minute)})
	worker.ModelSilence = &core.ModelSilence{Message: "No answer from the model provider for 2 min", Seconds: 130}

	summary := SummarizeWorker(data, worker, cardNow)
	if summary.Word != "working" || summary.Silence != "2 min" {
		t.Fatalf("summary = %q silent %q, want working silent 2 min", summary.Word, summary.Silence)
	}

	worker.ModelSilence = &core.ModelSilence{Seconds: 45}
	if summary := SummarizeWorker(data, worker, cardNow); summary.Silence != "45 s" {
		t.Fatalf("silence = %q, want 45 s", summary.Silence)
	}
}
