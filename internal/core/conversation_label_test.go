package core

import (
	"context"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func startLabelTestService(t *testing.T, state string) (*Service, func()) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, state, "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop()
		service.WaitForShutdown()
	})
	service.backends.Register(worker.OpenCode, reopeningBackend{})

	return service, stop
}

func startLabelTestWorker(t *testing.T, service *Service, owner WorkerOwner, label string) Receipt {
	t.Helper()
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode,
		Task: "Work", WorkerOwner: owner, ConversationLabel: label})
	if err != nil {
		t.Fatal(err)
	}
	waitForOwnerTestRequest(t, service, receipt)

	return receipt
}

func TestConversationLabelAppliesToOldAndNewWorkers(t *testing.T) {
	t.Parallel()
	service, _ := startLabelTestService(t, t.TempDir())
	directory := WorkerOwner{OwnerID: "owner-a", OwnerLabel: "bo"}

	first := startLabelTestWorker(t, service, directory, "")
	requireSnapshotOwner(t, service, first.WorkerID, "owner-a", "bo")

	second := startLabelTestWorker(t, service, directory, "  Work day\n feedback ")
	requireSnapshotOwner(t, service, first.WorkerID, "owner-a", "Work day feedback")
	requireSnapshotOwner(t, service, second.WorkerID, "owner-a", "Work day feedback")

	third := startLabelTestWorker(t, service, directory, "")
	requireSnapshotOwner(t, service, third.WorkerID, "owner-a", "Work day feedback")
}

func TestConversationLabelCanBeSetAgain(t *testing.T) {
	t.Parallel()
	service, _ := startLabelTestService(t, t.TempDir())
	owner := WorkerOwner{OwnerID: "owner-a", OwnerLabel: "bo"}
	first := startLabelTestWorker(t, service, owner, "First topic")
	second := startLabelTestWorker(t, service, owner, "")

	followup, err := service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "More", WorkerOwner: owner,
		ConversationLabel: "Second topic"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	waitForOwnerTestRequest(t, service, followup)

	requireSnapshotOwner(t, service, first.WorkerID, "owner-a", "Second topic")
	requireSnapshotOwner(t, service, second.WorkerID, "owner-a", "Second topic")
}

func TestConversationLabelSurvivesRestartAndOlderCLI(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	service, stop := startLabelTestService(t, state)
	owner := WorkerOwner{OwnerID: "owner-a", OwnerLabel: "bo"}
	first := startLabelTestWorker(t, service, owner, "Release audit")
	stop()
	service.WaitForShutdown()

	restored := restartService(t, state)
	requireSnapshotOwner(t, restored, first.WorkerID, "owner-a", "Release audit")
	restored.backends.Register(worker.OpenCode, reopeningBackend{})

	// An older CLI sends only the directory name.
	next := startLabelTestWorker(t, restored, owner, "")
	requireSnapshotOwner(t, restored, next.WorkerID, "owner-a", "Release audit")

	followup, err := restored.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "More", WorkerOwner: owner}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	waitForOwnerTestRequest(t, restored, followup)
	requireSnapshotOwner(t, restored, first.WorkerID, "owner-a", "Release audit")
}

func TestConversationLabelStaysWithItsOwner(t *testing.T) {
	t.Parallel()
	service, _ := startLabelTestService(t, t.TempDir())
	a := startLabelTestWorker(t, service, WorkerOwner{OwnerID: "owner-a", OwnerLabel: "bo"}, "Topic A")
	b := startLabelTestWorker(t, service, WorkerOwner{OwnerID: "owner-b", OwnerLabel: "bo"}, "")

	requireSnapshotOwner(t, service, a.WorkerID, "owner-a", "Topic A")
	requireSnapshotOwner(t, service, b.WorkerID, "owner-b", "bo")

	// A caller without an identity has no conversation to label.
	anonymous := startLabelTestWorker(t, service, WorkerOwner{}, "Ignored")
	requireSnapshotOwner(t, service, anonymous.WorkerID, "", "")
}

func TestConversationLabelIsCleanedAndLimited(t *testing.T) {
	t.Parallel()
	service, _ := startLabelTestService(t, t.TempDir())
	long := strings.Repeat("x", 200)
	receipt := startLabelTestWorker(t, service, WorkerOwner{OwnerID: "owner-a"}, "\x1b[31mRed\x1b[0m"+long)

	for _, w := range service.Snapshot().Workers {
		if w.ID == receipt.WorkerID {
			if !strings.HasPrefix(w.OwnerLabel, "Red") || strings.ContainsRune(w.OwnerLabel, 0x1b) ||
				len([]rune(w.OwnerLabel)) != maxOwnerLabelLength {
				t.Fatalf("label = %q, want cleaned and cut to %d", w.OwnerLabel, maxOwnerLabelLength)
			}
			return
		}
	}
	t.Fatal("worker missing")
}

func TestRenameConversationLabelsOnlyThatConversation(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	service, stop := startLabelTestService(t, state)
	a1 := startLabelTestWorker(t, service, WorkerOwner{OwnerID: "owner-a", OwnerLabel: "bo"}, "")
	a2 := startLabelTestWorker(t, service, WorkerOwner{OwnerID: "owner-a", OwnerLabel: "bo"}, "")
	b := startLabelTestWorker(t, service, WorkerOwner{OwnerID: "owner-b", OwnerLabel: "bo"}, "")

	if _, err := service.RenameConversation("owner-a", " "); err == nil {
		t.Fatal("accepted an empty label")
	}
	if _, err := service.RenameConversation("missing", "Topic"); err == nil {
		t.Fatal("renamed an unknown conversation")
	}
	if _, err := service.RenameConversation("owner-a", "Renamed"); err != nil {
		t.Fatal(err)
	}

	requireSnapshotOwner(t, service, a1.WorkerID, "owner-a", "Renamed")
	requireSnapshotOwner(t, service, a2.WorkerID, "owner-a", "Renamed")
	requireSnapshotOwner(t, service, b.WorkerID, "owner-b", "bo")

	stop()
	service.WaitForShutdown()
	restored := restartService(t, state)
	requireSnapshotOwner(t, restored, a1.WorkerID, "owner-a", "Renamed")
	requireSnapshotOwner(t, restored, b.WorkerID, "owner-b", "bo")
}
