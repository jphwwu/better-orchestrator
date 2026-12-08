package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestArchiveKeepsHealthyHistoryInAndAfterCorruptSessions(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(stateDirectoryEnv, root)
	broken := filepath.Join(root, sessionsDirectory, "broken")
	stopped := filepath.Join(root, sessionsDirectory, "stopped")
	for _, dir := range []string{broken, stopped} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}

	writeClosedArchiveWorker(t, root, "First", "shared_health")
	writeClosedArchiveWorker(t, broken, "Second", "private_health")
	writeClosedArchiveWorker(t, stopped, "Third", "stopped_health")
	outside := t.TempDir()
	metadata, err := json.Marshal(SessionInfo{ID: "wrong", Label: "Stopped session", StateDir: outside, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stopped, sessionFile), metadata, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(root, "request_aa_broken_root.json"),
		filepath.Join(broken, "request_aa_broken_private.json"),
		filepath.Join(broken, sessionFile),
	} {
		if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	archive, err := Archive()
	if err == nil || !strings.Contains(err.Error(), "request_aa_broken_root.json") ||
		!strings.Contains(err.Error(), "request_aa_broken_private.json") || !strings.Contains(err.Error(), "archive label for broken") {
		t.Fatalf("archive load did not report each damaged record: %v", err)
	}
	if len(archive) != 3 {
		t.Fatalf("archive lost readable conversations: %+v", archive)
	}
	for i, expected := range []SessionInfo{
		{ID: SharedSessionID, Label: SharedSessionID, StateDir: root, Shared: true},
		{ID: "broken", Label: "broken", StateDir: broken},
		{ID: "stopped", Label: "Stopped session", StateDir: stopped},
	} {
		if archived := archive[i]; archived.Session != expected || archived.SessionLabel != expected.Label {
			t.Fatalf("archive session %d = %+v, want %+v", i, archived.Session, expected)
		}
	}
}

func writeClosedArchiveWorker(t *testing.T, directory, name, id string) {
	t.Helper()
	worker := core.Worker{ID: "worker_" + id, WorkerIdentity: core.WorkerIdentity{Name: name}, Role: "read-only", Closed: true}
	request := core.Request{
		Receipt: core.Receipt{WorkerID: worker.ID, RequestID: "request_" + id},
		Sender:  core.Coordinator, Sequence: 1, Status: "completed", Reply: "Saved reply",
	}
	data, err := json.Marshal(struct {
		Worker  core.Worker  `json:"worker"`
		Request core.Request `json:"request"`
	}{Worker: worker, Request: request})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, request.RequestID+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
