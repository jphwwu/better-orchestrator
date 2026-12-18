package core

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWorkerRunLabelSurvivesTransferAndRecovery(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	service, err := NewService(ctx, state, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop()
		service.WaitForShutdown()
	})

	service.backends.Register(worker.OpenCode, reopeningBackend{})
	input := StartInput{
		Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Inspect the checkout",
		SubmissionID: "release-audit", RunLabel: "\x1b[31mRelease\x1b[0m\n audit\u202e",
		WorkerOwner: WorkerOwner{OwnerID: "initial-owner"},
	}
	start, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}

	if result, err := service.Wait(t.Context(), start.RequestID); err != nil || result.Status != completed {
		t.Fatalf("start request = %+v, %v", result, err)
	}
	assertRunLabel(t, service, start, "Release audit")

	name := "Checkout reviewer"
	if updated, err := service.RenameWorker(RenameInput{WorkerID: start.WorkerID, Name: &name}); err != nil || updated.RunLabel != "Release audit" {
		t.Fatalf("name-only update = %+v, %v", updated, err)
	}

	followup, err := service.Submit(SubmitInput{WorkerID: start.WorkerID, Task: "Check the release branch",
		WorkerOwner: WorkerOwner{OwnerID: "new-owner", OwnerLabel: "Next project"}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := service.Wait(t.Context(), followup.RequestID); err != nil || result.Status != completed {
		t.Fatalf("follow-up request = %+v, %v", result, err)
	}
	assertRunLabel(t, service, followup, "Release audit")

	label := " Release\tfollow-up "
	if updated, err := service.RenameWorker(RenameInput{WorkerID: start.WorkerID, RunLabel: &label}); err != nil || updated.Name != name || updated.RunLabel != "Release follow-up" {
		t.Fatalf("run-only update = %+v, %v", updated, err)
	}
	if replay, err := service.Start(input); err != nil || !reflect.DeepEqual(replay, start) {
		t.Fatalf("retry after relabeling = %+v, %v, want %+v", replay, err, start)
	}

	stop()
	service.WaitForShutdown()
	restored := restartService(t, state)
	restored.backends.Register(worker.OpenCode, reopeningBackend{})
	assertRunLabel(t, restored, start, "Release follow-up")
	requireSnapshotOwner(t, restored, start.WorkerID, "new-owner", "Next project")
	if replay, err := restored.Start(input); err != nil || !reflect.DeepEqual(replay, start) {
		t.Fatalf("retry after recovery = %+v, %v, want %+v", replay, err, start)
	}

	input.RunLabel = "another run"
	if _, err := restored.Start(input); err == nil || !strings.Contains(err.Error(), "different submission") {
		t.Fatalf("retry with a different run label returned %v", err)
	}

	empty := ""
	updated, err := restored.RenameWorker(RenameInput{WorkerID: start.WorkerID, Name: &empty, RunLabel: &empty})
	if err != nil || updated.RunLabel != "" || updated.Name != filepath.Base(input.Repository) {
		t.Fatalf("clear name and label = %+v, %v", updated, err)
	}
	assertRunLabel(t, restartService(t, state), start, "")
}

func assertRunLabel(t *testing.T, service *Service, receipt Receipt, want string) {
	t.Helper()
	status, err := service.Status(receipt.RequestID)
	if err != nil || status.RunLabel != want {
		t.Fatalf("request %s run label = %q, %v, want %q", receipt.RequestID, status.RunLabel, err, want)
	}

	for view, workers := range map[string][]Worker{"list": service.List().Workers, "snapshot": service.Snapshot().Workers} {
		if len(workers) != 1 || workers[0].ID != receipt.WorkerID || workers[0].RunLabel != want {
			t.Fatalf("%s workers = %+v, want worker %s with run label %q", view, workers, receipt.WorkerID, want)
		}
	}
}
