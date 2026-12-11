package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

// lastCopilotModel is the model the fake was last asked to set.
func lastCopilotModel(t *testing.T, log string) string {
	t.Helper()
	model := ""
	for _, line := range fakeLogLines(t, log) {
		var entry struct {
			Method string `json:"method"`
			Params struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Method == "session/set_config_option" && entry.Params.ConfigID == "model" {
			model = entry.Params.Value
		}
	}
	return model
}

func TestRestartRequestOfACopilotWorkerTakesABareModelIDAndRefusesAnUnknownOne(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.WaitTask)
	waitForReply(t, f.service, receipt.RequestID)

	_, err := f.service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Model: "gpt-9-imaginary"})
	if err == nil || !strings.Contains(err.Error(), "gpt-9-imaginary") || !strings.Contains(err.Error(), "claude-opus-5.5") {
		t.Fatalf("restart on an unknown model = %v, want a refusal with the catalog", err)
	}
	if status, _ := f.service.Status(receipt.RequestID); status.finished() {
		t.Fatalf("the refused restart ended the request: %s", status.Status)
	}

	result, err := f.service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Model: "claude-opus-5.5"})
	if err != nil {
		t.Fatal(err)
	}
	// The task waits again for a cancel in the new worker.
	waitForReply(t, f.service, result.RequestID)
	if model := lastCopilotModel(t, f.log); model != "claude-opus-5.5" {
		t.Fatalf("the new worker set model %q", model)
	}
	if _, err := f.service.Cancel(result.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	f.wait(t, result.RequestID)
}

// The caller's context bounds the check of the new model: a caller that
// gave up gets no restart.
func TestFailedCopilotRequestRestartIsRefusedOnceTheCallerGaveUp(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.ExitTask)
	if status := f.wait(t, receipt.RequestID); status.Status != "failed" {
		t.Fatalf("request = %s", status.Status)
	}
	starts := f.starts(t)

	gaveUp, cancel := context.WithCancel(t.Context())
	cancel()
	if retried, err := f.service.RestartWithModel(gaveUp, receipt.WorkerID, codex.ModelSettings{Model: "claude-opus-5.5"}); err == nil {
		t.Fatalf("restart after the caller gave up = %+v, want a refusal", retried)
	}
	if after := f.starts(t); after != starts {
		t.Fatalf("%d Copilot processes started after the caller gave up", after-starts)
	}
}

func TestFailedCopilotRequestRestartsOnABareModelIDAndRefusesAnUnknownOne(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.ExitTask)
	if status := f.wait(t, receipt.RequestID); status.Status != "failed" {
		t.Fatalf("request = %s", status.Status)
	}

	_, err := f.service.RestartWithModel(t.Context(), receipt.WorkerID, codex.ModelSettings{Model: "gpt-9-imaginary"})
	if err == nil || !strings.Contains(err.Error(), "gpt-9-imaginary") || !strings.Contains(err.Error(), "claude-opus-5.5") {
		t.Fatalf("restart on an unknown model = %v, want a refusal with the catalog", err)
	}

	retried, err := f.service.RestartWithModel(t.Context(), receipt.WorkerID, codex.ModelSettings{Model: "claude-opus-5.5"})
	if err != nil {
		t.Fatal(err)
	}
	f.wait(t, retried.RequestID)
	if model := lastCopilotModel(t, f.log); model != "claude-opus-5.5" {
		t.Fatalf("the retried request's session set model %q", model)
	}
}
