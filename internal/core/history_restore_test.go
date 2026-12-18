package core

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// restartedWriter restarts the fixture's writer with restart and waits until
// the new worker finished its first request.
func restartedWriter(t *testing.T, f *restartFixture, restart func(context.Context, RestartInput) (RestartResult, error)) RestartResult {
	t.Helper()
	result, err := restart(t.Context(), RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"})
	if err != nil || result.WorkerID == "" {
		t.Fatalf("restart = %+v, %v", result, err)
	}
	f.nextRun(t)
	if _, err := f.service.Wait(t.Context(), result.RequestID); err != nil {
		t.Fatal(err)
	}
	return result
}

func restartPaths(f *restartFixture) map[string]func(context.Context, RestartInput) (RestartResult, error) {
	return map[string]func(context.Context, RestartInput) (RestartResult, error){
		"restart_request": func(ctx context.Context, input RestartInput) (RestartResult, error) {
			return f.service.RestartOwnedRequest(ctx, input, WorkerOwner{OwnerID: restartOwner})
		},
		"TUI": f.service.RestartRequest,
	}
}

func TestServiceStartsAgainAfterAWriterWasRestarted(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"restart_request", "TUI"} {
		t.Run(path, func(t *testing.T) {
			f := startRestartFixture(t, writing)
			result := restartedWriter(t, f, restartPaths(f)[path])

			restored := restartService(t, f.service.stateDir)

			assertRestoredRestart(t, restored, f, result)
			fresh, err := restored.Status(result.RequestID)
			if err != nil || fresh.Worktree == nil || fresh.Worktree.Path != f.first.checkout || fresh.WorkerClosed {
				t.Fatalf("new worker after the restore = worktree %+v, closed %t, %v", fresh.Worktree, fresh.WorkerClosed, err)
			}
		})
	}
}

func TestServiceStartsAgainAfterTheRestartedWritersWorktreeWasRemoved(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, writing)
	result := restartedWriter(t, f, restartPaths(f)["restart_request"])
	fresh, err := f.service.Status(result.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	// The cleanup removes only a worktree whose commits reached the repository.
	for _, listed := range f.service.Snapshot().Workers {
		if listed.ID == result.WorkerID {
			gitFixture(t, listed.Repository, "merge", "--ff-only", fresh.Worktree.Branch)
		}
	}
	if err := f.service.CloseWorker(t.Context(), result.WorkerID); err != nil {
		t.Fatal(err)
	}
	cleanup := NewArchivedCleanup(f.service.stateDir, result.WorkerID)
	preview, err := cleanup.Preview(t.Context())
	if err != nil || preview.Token == "" {
		t.Fatalf("cleanup preview = %+v, %v", preview, err)
	}
	if _, err := cleanup.Remove(t.Context(), preview.Token); err != nil {
		t.Fatal(err)
	}

	restored := restartService(t, f.service.stateDir)

	assertRestoredRestart(t, restored, f, result)
	fresh, err = restored.Status(result.RequestID)
	if err != nil || !fresh.WorktreeRemoved || !fresh.WorkerClosed {
		t.Fatalf("new worker after the restore = removed %t, closed %t, %v", fresh.WorktreeRemoved, fresh.WorkerClosed, err)
	}
}

func assertRestoredRestart(t *testing.T, restored *Service, f *restartFixture, result RestartResult) {
	t.Helper()
	old, err := restored.Status(f.receipt.RequestID)
	if err != nil || !old.WorkerClosed || old.RestartedAs == nil || old.RestartedAs.WorkerID != result.WorkerID {
		t.Fatalf("old worker after the restore = closed %t, restarted as %+v, %v", old.WorkerClosed, old.RestartedAs, err)
	}
}

// finishedWriter starts a writer on service and waits for its first request.
func finishedWriter(t *testing.T, service *Service, task string) RequestStatus {
	t.Helper()
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Role: writing,
		Model: "provider/model", Task: task})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}
	status, err := service.Status(receipt.RequestID)
	if err != nil || status.Worktree == nil {
		t.Fatalf("writer = %+v, %v", status, err)
	}
	return status
}

// rewriteRecord changes a worker record the way a bug or a
// hand edit would, and returns the record's new bytes.
func rewriteRecord(t *testing.T, stateDir, requestID string, change func(worker map[string]any)) []byte {
	t.Helper()
	path := filepath.Join(stateDir, workerFilename(readWorkerRecord(t, stateDir, requestID).ID))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	change(record["worker"].(map[string]any))
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return data
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buffer bytes.Buffer
	log.SetOutput(&buffer)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buffer
}

func TestAWorkerWhoseRecordsDisagreeIsLoadedClosedAndTheOthersRestore(t *testing.T) {
	service, _ := newModelService(t)
	good := finishedWriter(t, service, "Good task.")
	bad := finishedWriter(t, service, "Bad task.")
	recorded := rewriteRecord(t, service.stateDir, bad.RequestID, func(worker map[string]any) { worker["worktree"] = nil })
	logged := captureLog(t)

	restored := restartService(t, service.stateDir)

	if status, err := restored.Status(good.RequestID); err != nil || status.WorkerClosed || status.Worktree == nil {
		t.Fatalf("consistent worker = closed %t, worktree %+v, %v", status.WorkerClosed, status.Worktree, err)
	}
	if status, err := restored.Status(bad.RequestID); err != nil || !status.WorkerClosed {
		t.Fatalf("inconsistent worker = closed %t, %v", status.WorkerClosed, err)
	}
	want := []HistoryProblem{{WorkerID: bad.WorkerID, Files: []string{bad.RequestID + ".json", workerFilename(bad.WorkerID)}, Reason: "worker role and checkout disagree"}}
	if problems := restored.HistoryProblems(); !reflect.DeepEqual(problems, want) {
		t.Fatalf("history problems = %+v, want %+v", problems, want)
	}
	if snapshot := restored.Snapshot(); !reflect.DeepEqual(snapshot.HistoryProblems, want) {
		t.Fatalf("snapshot history problems = %+v", snapshot.HistoryProblems)
	}
	if text := logged.String(); !strings.Contains(text, bad.WorkerID) || !strings.Contains(text, "worker role and checkout disagree") {
		t.Fatalf("service log = %q", text)
	}

	if data, err := os.ReadFile(filepath.Join(service.stateDir, workerFilename(bad.WorkerID))); err != nil || !bytes.Equal(data, recorded) {
		t.Fatalf("the inconsistent worker's record changed: %v", err)
	}
	if _, err := os.Stat(bad.Worktree.Path); err != nil {
		t.Fatalf("the inconsistent worker lost its worktree: %v", err)
	}
	if !branchExists(t, bad.Worktree.Path, bad.Worktree.Branch) {
		t.Fatalf("the inconsistent worker lost its branch %s", bad.Worktree.Branch)
	}
}

// A worker whose latest record cannot be read would otherwise load open
// from its earlier records, as if the latest request never happened: it is
// loaded closed with every record of its own named, and its files stay.
func TestAWorkerWithABrokenLatestRecordIsLoadedClosed(t *testing.T) {
	t.Parallel()
	for name, breakRecord := range map[string]func(data []byte) []byte{
		"cut off": func(data []byte) []byte { return data[:len(data)*2/3] },
		"invalid sequence": func(data []byte) []byte {
			var record map[string]any
			if err := json.Unmarshal(data, &record); err != nil {
				t.Fatal(err)
			}
			record["request"].(map[string]any)["sequence"] = -1
			changed, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			return changed
		},
	} {
		t.Run(name, func(t *testing.T) {
			service, _ := newModelService(t)
			good := finishedWriter(t, service, "Good task.")
			first := finishedWriter(t, service, "First task.")
			latest, err := service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Second task."}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.Wait(t.Context(), latest.RequestID); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(service.stateDir, latest.RequestID+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			broken := breakRecord(data)
			if err := os.WriteFile(path, broken, 0600); err != nil {
				t.Fatal(err)
			}

			restored := restartService(t, service.stateDir)

			if status, err := restored.Status(good.RequestID); err != nil || status.WorkerClosed {
				t.Fatalf("readable worker = closed %t, %v", status.WorkerClosed, err)
			}
			if status, err := restored.Status(first.RequestID); err != nil || !status.WorkerClosed {
				t.Fatalf("worker with a broken latest record = closed %t, %v", status.WorkerClosed, err)
			}
			problems := restored.HistoryProblems()
			wantFiles := []string{first.RequestID + ".json", latest.RequestID + ".json", workerFilename(first.WorkerID)}
			slices.Sort(wantFiles)
			if len(problems) != 1 || problems[0].WorkerID != first.WorkerID || !reflect.DeepEqual(problems[0].Files, wantFiles) ||
				!strings.Contains(problems[0].Reason, latest.RequestID+".json") {
				t.Fatalf("history problems = %+v", problems)
			}
			if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, broken) {
				t.Fatalf("the broken record changed: %v", err)
			}
		})
	}
}

func TestABrokenRecordFileIsReportedAndTheOthersRestore(t *testing.T) {
	t.Parallel()
	service, _ := newModelService(t)
	good := finishedWriter(t, service, "Good task.")
	broken := filepath.Join(service.stateDir, "request_BROKEN.json")
	if err := os.WriteFile(broken, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}

	restored := restartService(t, service.stateDir)

	if status, err := restored.Status(good.RequestID); err != nil || status.WorkerClosed {
		t.Fatalf("readable worker = closed %t, %v", status.WorkerClosed, err)
	}
	problems := restored.HistoryProblems()
	if len(problems) != 1 || problems[0].WorkerID != "" || !reflect.DeepEqual(problems[0].Files, []string{"request_BROKEN.json"}) || problems[0].Reason == "" {
		t.Fatalf("history problems = %+v", problems)
	}
	if data, err := os.ReadFile(broken); err != nil || string(data) != "{not json" {
		t.Fatalf("the broken record changed: %q, %v", data, err)
	}
}
