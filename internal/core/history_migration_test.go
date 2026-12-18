package core

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWorkerAndRequestRecordsChangeIndependently(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(state.stateDir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := read("request_first.json")
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(before, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"worker", "worker_revision", "worker_requests", "worker_owner"} {
		if fields[key] != nil {
			t.Fatalf("request contains %s", key)
		}
	}
	next := run.worker
	next.OwnerID = "new owner"
	if err := state.saveWorker(run, next); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, read("request_first.json")) {
		t.Fatal("transfer rewrote the request")
	}
	saved := read("worker.worker.json")
	r := run.active.request
	r.Reply = "partial"
	if err := state.saveRequest(&run.active.request, r); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(saved, read("worker.worker.json")) {
		t.Fatal("request update rewrote the worker")
	}
	after := reopenState(t, state)
	if after.failedStarts["worker"].OwnerID != "new owner" || after.requests["request_first"].request.Reply != "partial" {
		t.Fatal("lost worker or request update")
	}
}

func TestMigrationPreservesOriginalsAndLeavesBrokenWorkersAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	original := map[string][]byte{}
	for _, id := range []string{"good", "bad"} {
		w := Worker{ID: id, Role: readOnly, NativeSessionID: "session"}
		if id == "bad" {
			w.Role = "unknown"
		}
		r := Request{Receipt: Receipt{WorkerID: id, RequestID: "request_" + id}, Status: completed, Reply: "saved"}
		name := r.RequestID + ".json"
		original[name] = writeArchiveFixture(t, filepath.Join(dir, name), historyRecord{Worker: w, Request: r})
	}
	before := stateTree(t, dir)
	if problems, err := CheckHistory(dir); err != nil || len(problems) != 1 || !reflect.DeepEqual(before, stateTree(t, dir)) {
		t.Fatalf("check = %v, %v or modified state", problems, err)
	}
	for range 2 {
		service := restartService(t, dir)
		if problems := service.HistoryProblems(); len(problems) != 1 || problems[0].WorkerID != "bad" {
			t.Fatalf("problems = %v", problems)
		}
		if got := onlyWorker(t, service); got.ID != "good" || got.NativeSessionID != "session" {
			t.Fatalf("worker = %+v", got)
		}
		for name, data := range original {
			saved, err := os.ReadFile(filepath.Join(dir, "history-v1-backup", name))
			if err != nil || !bytes.Equal(saved, data) {
				t.Fatalf("backup of %s: %v", name, err)
			}
			active, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || bytes.Equal(active, data) != (name == "request_bad.json") {
				t.Fatalf("unexpected migration of %s: %v", name, err)
			}
		}
	}
}

func TestCheckpointCannotReplaceACombinedRecordBeforeMigration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := Worker{ID: "worker", Role: readOnly}
	r := Request{Receipt: Receipt{WorkerID: w.ID, RequestID: "request_one"}, Status: completed}
	path := filepath.Join(dir, r.RequestID+".json")
	original := writeArchiveFixture(t, path, historyRecord{Worker: w, Request: r})
	state := newRequestState(dir)
	if skipped, err := state.readHistoryRecords(); err != nil || len(skipped) != 0 {
		t.Fatalf("read = %v, %v", skipped, err)
	}
	if err := state.checkpoint(&state.requests[r.RequestID].request); err == nil {
		t.Error("checkpoint accepted an unmigrated request")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("checkpoint replaced the combined record: %v", err)
	}
}

func TestMigrationLeavesSetAsideRecordsIntactThroughDeliveryAndCheckpoints(t *testing.T) {
	t.Parallel()
	for _, w := range []Worker{
		{ID: "worker", Role: "unknown"},
		{ID: "failed", Role: readOnly, StartupFailed: true},
		{ID: "starting", Role: readOnly, StartupPending: true},
	} {
		t.Run(w.ID, func(t *testing.T) {
			dir := t.TempDir()
			delivered := false
			r := Request{Receipt: Receipt{WorkerID: w.ID, RequestID: "request_bad"}, Status: completed}
			if w.StartupFailed || w.StartupPending {
				// Recovery detects a corrupt correction loop after it checks
				// the start. Migration must still leave that start alone.
				r.Correction = &CorrectionLoop{Limit: 1}
				r.Status = failed
				if w.StartupPending {
					r.Status = queued
				}
			}
			path := filepath.Join(dir, r.RequestID+".json")
			original := writeArchiveFixture(t, path, historyRecord{Worker: w, Request: r, Delivered: &delivered})
			service := restartService(t, dir)
			if problems := service.HistoryProblems(); len(problems) != 1 || problems[0].WorkerID != w.ID {
				t.Fatalf("problems = %v", problems)
			}
			if _, err := service.DeliveryStatus(r.RequestID); err != nil {
				t.Fatal(err)
			}
			if err := service.MarkResultRead(r.RequestID); err == nil {
				t.Error("recorded a read on a set-aside worker")
			}
			if err := service.checkpoint(&r); err == nil {
				t.Error("checkpoint accepted a set-aside worker")
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
				t.Errorf("the combined record changed: %s, %v", got, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, workerFilename(w.ID))); !os.IsNotExist(err) {
				t.Errorf("unexpected separate worker file: %v", err)
			}
		})
	}
}

func TestMigrationRestartsAtEveryWriteBoundary(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	original := map[string][]byte{}
	for _, id := range []string{"a", "b"} {
		w := Worker{ID: id, Role: readOnly, Closed: id == "a"}
		for i, suffix := range []string{"first", "last"} {
			r := Request{Receipt: Receipt{WorkerID: id, RequestID: "request_" + id + "_" + suffix}, Sequence: i + 1, Sender: Coordinator, Status: completed, Reply: suffix}
			name := r.RequestID + ".json"
			original[name] = writeArchiveFixture(t, filepath.Join(dir, name), historyRecord{Worker: w, Request: r})
		}
	}
	var crashes []string
	service := newService(t.Context(), dir, "", "")
	service.afterHistoryWrite = func() {
		copy := t.TempDir()
		if err := os.CopyFS(copy, os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
		crashes = append(crashes, copy)
	}
	if err := service.restore(); err != nil {
		t.Fatal(err)
	}
	// Two directories, four originals, six replacements, the commit,
	// publication of the backup and each record, and removing the journal.
	if len(crashes) < 21 {
		t.Fatalf("only %d writes observed", len(crashes))
	}
	for i, copy := range crashes {
		before := stateTree(t, copy)
		if closed, err := ReadClosedWorkers(copy); err != nil || len(closed) != 1 {
			t.Errorf("closed workers = %+v, %v", closed, err)
		}
		if archive, err := ReadArchive(copy); err != nil || len(archive) != 1 || len(archive[0].Requests) != 2 {
			t.Fatalf("write %d: archive = %v, %v", i, archive, err)
		}
		if problems, err := CheckHistory(copy); err != nil || len(problems) != 0 || !reflect.DeepEqual(before, stateTree(t, copy)) {
			t.Fatalf("write %d: check changed state or failed: %v, %v", i, problems, err)
		}
		for name, data := range original {
			path := filepath.Join(copy, name)
			if live, _ := os.ReadFile(path); !bytes.Equal(live, data) {
				if saved, err := os.ReadFile(filepath.Join(copy, historyBackup, name)); err != nil || !bytes.Equal(saved, data) {
					t.Fatalf("write %d replaced %s before backup", i, name)
				}
			}
		}
		for range 2 {
			restored := newService(t.Context(), copy, "", "")
			if err := restored.restore(); err != nil {
				t.Fatalf("write %d: %v", i, err)
			}
			if len(restored.HistoryProblems()) != 0 || len(restored.workers) != 2 || len(restored.requests) != 4 {
				t.Fatalf("write %d lost records: %+v", i, restored.HistoryProblems())
			}
			if _, err := os.Lstat(filepath.Join(copy, pendingHistory)); !os.IsNotExist(err) {
				t.Fatalf("write %d left pending files: %v", i, err)
			}
			if stages, err := filepath.Glob(filepath.Join(copy, ".history-stage-*")); err != nil || len(stages) != 0 {
				t.Fatalf("write %d left staging directories: %v, %v", i, stages, err)
			}
			for name, data := range original {
				if saved, err := os.ReadFile(filepath.Join(copy, historyBackup, name)); err != nil || !bytes.Equal(saved, data) {
					t.Fatalf("write %d lost original %s", i, name)
				}
				if live, err := os.ReadFile(filepath.Join(copy, name)); err != nil || bytes.Contains(live, []byte(`"worker":`)) {
					t.Fatalf("write %d did not split %s", i, name)
				}
			}
		}
	}
}

func TestMigrationCleansOnlyStagingDirectoriesEvenWithoutCombinedRecords(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{".history-stage-first", ".history-stage-second"} {
		stage := filepath.Join(dir, name, historyBackup)
		if err := os.MkdirAll(stage, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stage, "request_old.json"), []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(dir, historyBackup)
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, ".history-stage-link")); err != nil {
		t.Fatal(err)
	}
	before := stateTree(t, dir)
	if _, err := CheckHistory(dir); err != nil || !reflect.DeepEqual(before, stateTree(t, dir)) {
		t.Fatalf("probe failed or removed staging files: %v", err)
	}
	restartService(t, dir)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 || entries[0].Name() != ".history-stage-link" || entries[1].Name() != historyBackup {
		t.Fatalf("entries after start = %v, %v", entries, err)
	}
}

func TestMigrationBacksUpRepairedWorkersSeparately(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(id, role string) []byte {
		w := Worker{ID: id, Role: role}
		r := Request{Receipt: Receipt{WorkerID: id, RequestID: "request_" + id}, Status: completed}
		return writeArchiveFixture(t, filepath.Join(dir, r.RequestID+".json"), historyRecord{Worker: w, Request: r})
	}
	write("good", readOnly)
	write("bad", "unknown")
	if problems := restartService(t, dir).HistoryProblems(); len(problems) != 1 || problems[0].WorkerID != "bad" {
		t.Fatalf("first start = %v", problems)
	}
	first := filepath.Join(dir, historyBackup)
	before := stateTree(t, first)
	repaired := write("bad", readOnly)
	unchanged := stateTree(t, dir)
	problems, backup, err := CheckHistoryMigration(dir)
	if err != nil || len(problems) != 0 || backup != first+"-2" || !reflect.DeepEqual(unchanged, stateTree(t, dir)) {
		t.Fatalf("check = %v, %q, %v or changed state", problems, backup, err)
	}
	for range 2 {
		s := restartService(t, dir)
		if problems := s.HistoryProblems(); len(problems) != 0 || len(s.List().Workers) != 2 {
			t.Fatalf("restore = %v, %v", s.List(), problems)
		}
		if !reflect.DeepEqual(before, stateTree(t, first)) {
			t.Fatal("first backup changed")
		}
		if data, err := os.ReadFile(filepath.Join(backup, "request_bad.json")); err != nil || !bytes.Equal(data, repaired) {
			t.Fatalf("missing repaired record in second backup: %v", err)
		}
		if entries, err := os.ReadDir(backup); err != nil || len(entries) != 1 {
			t.Fatalf("expected just the repaired worker in the second backup: %v, %v", entries, err)
		}
		if _, next, err := CheckHistoryMigration(dir); err != nil || next != "" {
			t.Fatalf("unexpected further migration to %q: %v", next, err)
		}
	}
}

func TestMigrationLeavesInterruptedWorkerWithBrokenRemovalRecordUntouched(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := Worker{ID: "worker", Role: writing, Worktree: &Worktree{Path: "checkout"}}
	r := Request{Receipt: Receipt{WorkerID: w.ID, RequestID: "request_old"}, Status: working}
	path := filepath.Join(dir, "request_old.json")
	original := writeArchiveFixture(t, path, historyRecord{Worker: w, Request: r})
	if err := os.WriteFile(filepath.Join(dir, worktreeRemovalFilename(w.ID)), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		problems := restartService(t, dir).HistoryProblems()
		if len(problems) != 1 || problems[0].WorkerID != w.ID {
			t.Fatalf("problems = %v", problems)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
			t.Fatalf("record changed: %s, %v", got, err)
		}
	}
}

func TestMigrationLeavesUnreadableRecordsAndOtherSessionsInPlace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "sessions", "private")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	w := Worker{ID: "worker", Role: readOnly}
	r := Request{Receipt: Receipt{WorkerID: w.ID, RequestID: "request_old"}, Status: completed}
	for _, d := range []string{root, dir} {
		writeArchiveFixture(t, filepath.Join(d, "request_old.json"), historyRecord{Worker: w, Request: r})
	}
	malformed := filepath.Join(dir, "request_malformed.json")
	if err := os.WriteFile(malformed, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(dir, "request_denied.json")
	if err := os.WriteFile(unreadable, []byte("private"), 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0600) })
	before, err := os.Lstat(unreadable)
	if err != nil {
		t.Fatal(err)
	}
	problems := restartService(t, dir).HistoryProblems()
	if len(problems) != 2 {
		t.Fatalf("problems = %v", problems)
	}
	if after, err := os.Lstat(unreadable); err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
		t.Fatal("unreadable file changed")
	}
	if data, err := os.ReadFile(malformed); err != nil || string(data) != "{" {
		t.Fatal("malformed file changed")
	}
	if _, err := os.Lstat(filepath.Join(root, historyBackup)); !os.IsNotExist(err) {
		t.Fatal("private start migrated the shared service")
	}
	if _, err := os.Lstat(filepath.Join(dir, historyBackup, "request_old.json")); err != nil {
		t.Fatal(err)
	}
}

func TestSeparateRecordsRejectARequestTheWorkerNeverAccepted(t *testing.T) {
	t.Parallel()
	state, run := admittedWorker(t)
	if err := state.startRequest(run, run.worker, run.active); err != nil {
		t.Fatal(err)
	}
	extra := stateRequest("extra", 2)
	path := filepath.Join(state.stateDir, "request_extra.json")
	writeArchiveFixture(t, path, recordRequest(extra.request))
	before := stateTree(t, state.stateDir)
	restored := restartService(t, state.stateDir)
	problems := restored.HistoryProblems()
	if len(problems) != 1 || problems[0].WorkerID != run.worker.ID || !reflect.DeepEqual(before, stateTree(t, state.stateDir)) {
		t.Fatalf("unlisted request was accepted or written: %v", problems)
	}
}
