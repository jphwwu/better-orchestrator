package core

import (
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotBillingReachesWorkerSnapshotAndRequestStatus(t *testing.T) {
	run := &workerRun{worker: Worker{ID: "worker", Runtime: RuntimeOpenCode, Status: ready}}
	run.setOpenCodeAccess("github-copilot", "gpt-5", worker.Access{BillingMode: worker.BillingCopilot}, filepath.Join(t.TempDir(), "missing.json"))

	service := &Service{context: t.Context(), workers: []*workerRun{run}}

	snapshots := service.workerSnapshotsLocked()
	if len(snapshots) != 1 || snapshots[0].BillingMode != worker.BillingCopilot || !quotaUnavailable(snapshots[0].AccountQuota) {
		t.Fatalf("worker snapshot = %+v, want billing copilot_premium_requests and unavailable quota", snapshots)
	}

	status := service.requestWorkerStatusLocked(run, &requestRun{})
	if status.BillingMode != worker.BillingCopilot || !quotaUnavailable(status.AccountQuota) {
		t.Fatalf("request worker status = billing %q quota %+v, want copilot_premium_requests and unavailable quota", status.BillingMode, status.AccountQuota)
	}
}

func quotaUnavailable(quota *AccountQuota) bool {
	return quota != nil && quota.Status == "unavailable" && len(quota.Windows) == 0
}
