package integration

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCLISubmitAcceptsPositionalWorkerAndSkipsProfileReview(t *testing.T) {
	h := newSessionFixture(t)
	const profile = "reviewed"
	cliJSON[core.WorkerProfile](h, "profile", "save", profile, "--role", "writing", "--reviewer-runtime", "codex")
	started := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent)
	cliJSON[testRequest](h, "wait", started.RequestID)

	// A reviewing profile would be refused on this read-only worker.
	submitted := cliJSON[core.Receipt](h, "submit", started.WorkerID, "--task", independent, "--profile", profile, "--no-review")
	result := cliJSON[core.CoordinatorRequest](h, "wait", submitted.RequestID)
	if submitted.WorkerID != started.WorkerID || submitted.Reviewer != nil ||
		result.Status != "completed" || result.Review != nil || result.Reply != "Independent session still available." {
		t.Fatalf("unreviewed follow-up: receipt %+v, result %+v", submitted, result)
	}
}
