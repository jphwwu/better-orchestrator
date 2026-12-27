package integration

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestLostReviewReceiptReplaysOnceAfterRestart(t *testing.T) {
	h := newSessionFixture(t)
	owner := inCodexThread(h, deliveryOwnerSession)
	commitInitialFile(owner)
	writer := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing", "--run", "Release", "--task", readPathReviewWriterTask)
	waitForDeliveryWorkerReady(owner, writer.WorkerID)
	checkout := findWritingCheckout(t, cliJSON[listedWorktrees](owner, "list"), writer.WorkerID)
	writeTestFile(t, filepath.Join(checkout.Path, "answer"), "41\n")
	args := []string{"review", writer.RequestID, "--reviewer", "codex", "--reviewer", "codex,focus=tests", "--submission-id", "check-release"}
	loseTargetedDelivery(t, owner, args...)
	var first string
	pollUntil(t, func() bool {
		r := cliJSON[core.RequestStatus](owner, "status", writer.RequestID)
		if r.Review == nil || r.Review.Status != "clean" {
			return false
		}
		first = r.Review.ReviewerRequestID
		return true
	})
	h.crash()
	h.startService()
	type response struct {
		data []byte
		err  error
	}
	replies := make(chan response, 2)
	for range 2 {
		go func() {
			data, err := owner.command(args...).CombinedOutput()
			replies <- response{data, err}
		}()
	}
	for range 2 {
		result := <-replies
		var replay testReceipt
		if result.err != nil || json.Unmarshal(result.data, &replay) != nil || replay.RequestID != first {
			t.Fatalf("review replay: %s (%v), want %s", result.data, result.err, first)
		}
	}
	list := cliJSON[core.WorkerList](owner, "list", "--adopted-change", writer.RequestID)
	session := connectMCP(owner)
	mcpReplay := mcpJSON[testReceipt](owner, session, "review_request", map[string]any{
		"request_id": writer.RequestID, "submission_id": "check-release",
		"reviewer": map[string]any{"reviewers": []map[string]string{{"runtime": "codex"}, {"runtime": "codex", "focus": "tests"}}},
	})
	if mcpReplay.RequestID != first {
		t.Fatalf("MCP replay = %+v, want %s", mcpReplay, first)
	}
	mcpList := mcpJSON[core.WorkerList](owner, session, "list_workers", map[string]any{"adopted_changes": []string{writer.RequestID}})
	for _, costs := range []core.WorkerList{list, mcpList} {
		if len(costs.RunCostReports) != 1 {
			t.Fatalf("missing costs: %+v", costs)
		}
		for _, report := range costs.RunCostReports {
			if got := report.AdoptedChanges[writer.RequestID]; report.Full.Parts != 3 || got.Parts != 3 || !got.Incomplete || got.NotReported != 3 || len(got.Units) != 0 || report.LargestCreditStep != "" || report.ByStep["review"].Parts != 2 {
				t.Fatalf("unreported change costs: %+v", report)
			}
		}
	}
	if replies := waitForDelivery(owner); len(replies) != 3 {
		t.Fatalf("inspection or replay consumed a result: %+v", replies)
	}
}
