package core

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// stateTree describes every entry below dir: its mode, size, time and
// contents, so a test sees any write.
func stateTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		description := fmt.Sprintf("%v %d %d", info.Mode(), info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			description += " " + string(data)
		}
		tree[path] = description
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// readOnlyDirectory takes write access from dir until the test ends.
func readOnlyDirectory(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
}

func TestHistoryCheckReportsWhatAStartWouldNotRestoreAndChangesNothing(t *testing.T) {
	t.Parallel()
	service, _ := newModelService(t)
	good := finishedWriter(t, service, "Good task.")
	bad := finishedWriter(t, service, "Bad task.")
	rewriteRecord(t, service.stateDir, bad.RequestID, func(worker map[string]any) { worker["worktree"] = nil })
	if err := os.WriteFile(filepath.Join(service.stateDir, "request_BROKEN.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	// An interrupted start that adopted a worktree would give it back in a
	// start, never in the check.
	pending, _ := startBlockedWritingWorker(t, service.stateDir)
	pendingTree := readWorkerRecord(t, service.stateDir, pending.RequestID).Worktree
	rewriteRecord(t, service.stateDir, pending.RequestID, func(worker map[string]any) { worker["adopted_from"] = "worker_SOURCE" })
	readOnlyDirectory(t, service.stateDir)
	before := stateTree(t, service.stateDir)

	problems, err := CheckHistory(service.stateDir)

	if err != nil {
		t.Fatalf("check = %v", err)
	}
	want := []HistoryProblem{{WorkerID: bad.WorkerID, Files: []string{bad.RequestID + ".json", workerFilename(bad.WorkerID)}, Reason: "worker role and checkout disagree"}}
	if len(problems) != 2 || !reflect.DeepEqual(problems[1:], want) || !reflect.DeepEqual(problems[0].Files, []string{"request_BROKEN.json"}) {
		t.Fatalf("problems = %+v", problems)
	}
	if after := stateTree(t, service.stateDir); !reflect.DeepEqual(after, before) {
		for path, description := range after {
			if before[path] != description {
				t.Errorf("the check changed %s", path)
			}
		}
		t.Fatal("the check changed the state directory")
	}
	if _, err := os.Stat(pendingTree.Path); err != nil {
		t.Fatalf("the check rolled back the interrupted start: %v", err)
	}
	if owner, err := os.ReadFile(filepath.Join(pendingTree.GitDir, worktreeOwnerFile)); err != nil || string(owner) != pending.WorkerID {
		t.Fatalf("the check gave the adopted worktree back: owner %q, %v", owner, err)
	}
	if _, err := service.Status(good.RequestID); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryCheckReportsInterruptedStartsInRecordOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var want []string
	for i := range 12 {
		id := fmt.Sprintf("request_%02d", i)
		// Reverse worker IDs so the order is defined by the records.
		w := Worker{ID: fmt.Sprintf("worker_%02d", 12-i), StartupPending: true, Role: "unknown"}
		r := Request{Receipt: Receipt{RequestID: id, WorkerID: w.ID}, Sequence: 1, Sender: Coordinator, Status: queued}
		writeArchiveFixture(t, filepath.Join(dir, id+".json"), historyRecord{Worker: w, Request: r})
		want = append(want, w.ID)
	}
	problems, err := CheckHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range problems {
		got = append(got, p.WorkerID)
		if len(p.Files) != 1 || !isRequestFile(p.Files[0]) {
			t.Fatalf("unexpected files for combined record: %v", p.Files)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("interrupted starts = %v, want %v", got, want)
	}
}

func TestHistoryCheckFailsForAStateDirectoryItCannotRead(t *testing.T) {
	t.Parallel()
	if _, err := CheckHistory(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("the check accepted a state directory that does not exist")
	}
}

func TestHistoryCheckReadsRecordsThatAreReplacedMeanwhile(t *testing.T) {
	t.Parallel()
	service, _ := newModelService(t)
	writer := finishedWriter(t, service, "Task.")
	record := filepath.Join(service.stateDir, writer.RequestID+".json")
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	replaced := make(chan error, 1)
	go func() {
		// The service replaces a record the same way: a new file renamed over it.
		for {
			select {
			case <-stop:
				replaced <- nil
				return
			default:
			}
			replacement := record + ".new"
			if err := os.WriteFile(replacement, data, 0600); err != nil {
				replaced <- err
				return
			}
			if err := os.Rename(replacement, record); err != nil {
				replaced <- err
				return
			}
		}
	}()
	for range 50 {
		if problems, err := CheckHistory(service.stateDir); err != nil || len(problems) != 0 {
			close(stop)
			t.Fatalf("check during a replacement = %+v, %v", problems, err)
		}
	}
	close(stop)
	if err := <-replaced; err != nil {
		t.Fatal(err)
	}
}

func TestAnInterruptedStartWhoseRecordsDisagreeKeepsItsCheckout(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	receipt, repo := startBlockedWritingWorker(t, stateDir)
	tree := readWorkerRecord(t, stateDir, receipt.RequestID).Worktree
	recorded := rewriteRecord(t, stateDir, receipt.RequestID, func(worker map[string]any) {
		worker["role"] = readOnly
		worker["adopted_from"] = "worker_SOURCE"
	})

	restored := restartService(t, stateDir)

	problems := restored.HistoryProblems()
	wantFiles := []string{receipt.RequestID + ".json", workerFilename(receipt.WorkerID)}
	if len(problems) != 1 || problems[0].WorkerID != receipt.WorkerID || !reflect.DeepEqual(problems[0].Files, wantFiles) || !strings.Contains(problems[0].Reason, "disagree") {
		t.Fatalf("problems = %+v", problems)
	}
	if _, err := os.Stat(tree.Path); err != nil {
		t.Fatalf("the interrupted start lost its checkout: %v", err)
	}
	if !branchExists(t, repo, tree.Branch) {
		t.Fatalf("the interrupted start lost its branch %s", tree.Branch)
	}
	if owner, err := os.ReadFile(filepath.Join(tree.GitDir, worktreeOwnerFile)); err != nil || string(owner) != receipt.WorkerID {
		t.Fatalf("the worktree owner = %q, %v", owner, err)
	}
	if data, err := os.ReadFile(filepath.Join(stateDir, workerFilename(receipt.WorkerID))); err != nil || !bytes.Equal(data, recorded) {
		t.Fatalf("the interrupted start's record changed: %v", err)
	}
}
