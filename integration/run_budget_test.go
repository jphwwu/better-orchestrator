package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRunBudgetReplaysLostStartAcrossServiceRestart(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "fake.log")
	copilottest.Install(t, executable)
	copilottest.Set(t, copilottest.LogVariable, log)
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	args := []string{"start", "--repo", h.repo, "--runtime", "copilot",
		"--run", "Release", "--run-budget", "release-1,20000000000,20000000000",
		"--submission-id", "budgeted-start", "--task", "Inspect the synthetic checkout."}

	loseTargetedDelivery(t, owner, args...)
	list := cliJSON[core.WorkerList](owner, "list")
	if len(list.Workers) != 1 {
		t.Fatalf("workers after a lost response = %+v", list.Workers)
	}
	w := list.Workers[0]
	pollUntil(t, func() bool {
		status := cliJSON[core.CoordinatorRequest](owner, "status", w.LatestRequestID)
		if status.Status == "failed" {
			t.Fatalf("fake runtime could not complete: %s", status.Error)
		}
		return status.Status == "completed" && status.Cost != nil &&
			status.Cost.Credits != nil && status.Cost.Credits.NanoAIU != nil
	})
	h.crash()
	h.startService()

	// Two separate CLI processes can recover the same receipt. Inspection
	// and receipt replay do not consume the request's delivery.
	type response struct {
		output []byte
		err    error
	}
	responses := make(chan response, 2)
	for range 2 {
		go func() {
			output, err := owner.command(args...).CombinedOutput()
			responses <- response{output, err}
		}()
	}
	for range 2 {
		result := <-responses
		if result.err != nil {
			t.Fatalf("replayed start: %v: %s", result.err, result.output)
		}
		var replayed testReceipt
		if err := json.Unmarshal(result.output, &replayed); err != nil {
			t.Fatal(err)
		}
		if replayed.WorkerID != w.ID || replayed.RequestID != w.LatestRequestID {
			t.Fatalf("replayed receipt = %+v, want %s/%s", replayed, w.ID, w.LatestRequestID)
		}
	}
	list = cliJSON[core.WorkerList](owner, "list")
	report := list.RunCostReports[w.RunCostGroup]
	const spent = int64(15_680_000_000)
	if report.RunID != "release-1" || report.Full.Parts != 1 || report.Visible.Parts != 1 ||
		report.Budget == nil || report.Budget.SpentNanoAIU == nil || *report.Budget.SpentNanoAIU != spent ||
		report.Budget.RemainingNanoAIU == nil || *report.Budget.RemainingNanoAIU != 20_000_000_000-spent ||
		report.Budget.ReservedNanoAIU != 0 {
		t.Fatalf("replayed run accounting = %+v, budget %+v", report, report.Budget)
	}
	prompts := 0
	for _, line := range fakeLog(t, log) {
		var event struct {
			Method string
			Params struct{ Prompt []struct{ Text string } }
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Method == "session/prompt" {
			// A policy query is local to the CLI, not a model turn.
			if len(event.Params.Prompt) == 1 && event.Params.Prompt[0].Text == copilottest.PolicyCommand {
				continue
			}
			prompts++
		}
	}
	if prompts != 1 {
		t.Fatalf("the fake saw %d prompts, want one", prompts)
	}
	if pending := waitForDelivery(owner); len(pending) != 1 || pending[0].RequestID != w.LatestRequestID {
		t.Fatalf("pending delivery after receipt replay = %+v", pending)
	}
}
