package core

import (
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotBillingReachesWorkerSnapshotAndRequestStatus(t *testing.T) {
	t.Parallel()
	run := &workerRun{worker: Worker{ID: "worker", Runtime: RuntimeOpenCode, Status: ready}}
	run.setOpenCodeAccess("github-copilot", "gpt-5", worker.Access{BillingMode: worker.BillingCopilot}, filepath.Join(t.TempDir(), "missing.json"))

	service := &Service{context: t.Context(), requestState: requestState{workers: []*workerRun{run}}}

	snapshots := service.workerSnapshotsLocked()
	if len(snapshots) != 1 || snapshots[0].BillingMode != worker.BillingCopilot || snapshots[0].AccountQuota != nil {
		t.Fatalf("worker snapshot = %+v, want billing copilot_ai_credits and no quota", snapshots)
	}

	status := service.requestWorkerStatusLocked(run, &requestRun{})
	if status.BillingMode != worker.BillingCopilot || status.AccountQuota != nil {
		t.Fatalf("request worker status = billing %q quota %+v, want copilot_ai_credits and no quota", status.BillingMode, status.AccountQuota)
	}
}
