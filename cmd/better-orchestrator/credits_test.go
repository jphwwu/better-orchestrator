package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotMaxCreditsStartAndProfileFlags(t *testing.T) {
	var start core.StartInput
	var profile core.WorkerProfileInput
	startOptions, _ := startFlags(&start)
	for _, test := range []struct {
		parse func([]string) error
		input any
	}{
		{startOptions.Parse, &start},
		{profileFlags("save", &profile).Parse, &profile},
	} {
		if err := test.parse([]string{"--runtime", "copilot", "--max-credits", "30"}); err != nil {
			t.Error(err)
			continue
		}
		data, err := json.Marshal(test.input)
		if err != nil || !strings.Contains(string(data), `"max_credits":30`) {
			t.Errorf("wire input = %s (%v), want max_credits 30", data, err)
		}
	}
}

func TestPSShowsLatestCopilotCreditsWithoutARunLabel(t *testing.T) {
	nano := int64(430_000_000)
	w := core.Worker{Runtime: core.RuntimeCopilot, LatestRequestCost: &core.CostRecord{
		Credits: &worker.Credits{NanoAIU: &nano, State: worker.CreditsExact, Measured: true},
	}}
	row := workerRowFor(core.Snapshot{}, w, time.Now())
	if !strings.Contains(row.state, "0.43 credits (measured)") {
		t.Fatalf("ps state = %q, want latest request's credits", row.state)
	}
}
