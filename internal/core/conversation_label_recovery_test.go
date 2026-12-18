package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestConversationLabelCleaningRefusesEmptyAndKeepsGraphemes(t *testing.T) {
	t.Parallel()
	service, _ := startLabelTestService(t, t.TempDir())
	owner := WorkerOwner{OwnerID: "owner-a", OwnerLabel: "bo"}

	for _, label := range []string{"​", " \x1b[31m\x1b[0m ", "‮"} {
		_, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode,
			Task: "Work", WorkerOwner: owner, ConversationLabel: label})
		if err == nil {
			t.Fatalf("accepted the label %q that is empty after cleaning", label)
		}
	}

	// The 60th grapheme is "e" with a combining accent: two runes that stay together.
	receipt := startLabelTestWorker(t, service, owner, strings.Repeat("x", 59)+"ée​")
	want := strings.Repeat("x", 59) + "é"
	requireSnapshotOwner(t, service, receipt.WorkerID, "owner-a", want)
}

func TestConversationLabelsAgreeAfterACrashHalfwayThroughARelabel(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	service, stop := startLabelTestService(t, state)
	owner := WorkerOwner{OwnerID: "owner-a", OwnerLabel: "bo"}
	first := startLabelTestWorker(t, service, owner, "Old topic")
	second := startLabelTestWorker(t, service, owner, "")

	secondRecord := filepath.Join(state, workerFilename(second.WorkerID))
	stale, err := os.ReadFile(secondRecord)
	if err != nil {
		t.Fatal(err)
	}

	startLabelTestWorker(t, service, owner, "New topic")
	stop()
	service.WaitForShutdown()

	// The crash left the second worker's record behind with the old label.
	if err := os.WriteFile(secondRecord, stale, 0600); err != nil {
		t.Fatal(err)
	}

	restored := restartService(t, state)
	requireSnapshotOwner(t, restored, first.WorkerID, "owner-a", "New topic")
	requireSnapshotOwner(t, restored, second.WorkerID, "owner-a", "New topic")

	restored.backends.Register(worker.OpenCode, reopeningBackend{})
	next := startLabelTestWorker(t, restored, owner, "")
	requireSnapshotOwner(t, restored, next.WorkerID, "owner-a", "New topic")
}

func TestClaimAdoptsTheExplicitConversationLabel(t *testing.T) {
	t.Parallel()
	service, _ := startLabelTestService(t, t.TempDir())
	owner := WorkerOwner{OwnerID: "owner-a", OwnerLabel: "bo"}
	startLabelTestWorker(t, service, owner, "Release audit")
	loose := startLabelTestWorker(t, service, WorkerOwner{}, "")
	if _, err := service.DeliveryStatus(loose.RequestID); err != nil {
		t.Fatal(err)
	}

	if _, err := service.ClaimWorker(loose.WorkerID, owner); err != nil {
		t.Fatal(err)
	}
	requireSnapshotOwner(t, service, loose.WorkerID, "owner-a", "Release audit")
}
