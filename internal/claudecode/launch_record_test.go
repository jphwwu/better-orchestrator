package claudecode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// A writer's command has a record naming its group before it runs, and the
// record goes after the command ended.
func TestWritingLaunchIsNamedBeforeItRunsAndReleasedAfterItEnded(t *testing.T) {
	records := t.TempDir()
	seen := filepath.Join(t.TempDir(), "seen")
	l := launcher{owner: records, processes: &sandbox.ProcessMarker{}}
	cmd := exec.Command("/bin/sh", "-c", `cat "$1"/*.json > "$2"; echo out`, "fixture", records, seen)
	out, err := l.output(cmd)
	if err != nil || strings.TrimSpace(string(out)) != "out" {
		t.Fatalf("output = %q, %v", out, err)
	}
	data, _ := os.ReadFile(seen)
	if !strings.Contains(string(data), `"group":`) || strings.Contains(string(data), `"starting"`) {
		t.Fatalf("the record the command saw = %s, want its group named and no pending start", data)
	}
	if ids, err := runtimeowner.Pending(records); err != nil || len(ids) != 0 {
		t.Fatalf("records after the command ended = %v, %v", ids, err)
	}
}

// Without a record the command does not run.
func TestWritingLaunchDoesNotRunWithoutItsRecord(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	l := launcher{owner: filepath.Join(file, "records"), processes: &sandbox.ProcessMarker{}}
	if _, err := l.output(exec.Command("/bin/sh", "-c", `echo > "$1"`, "fixture", ran)); err == nil {
		t.Fatal("the command started without a record")
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the command ran")
	}
}

// A read-only worker has no owner directory and starts as before.
func TestReadOnlyLaunchMakesNoRecord(t *testing.T) {
	out, err := launcher{}.output(exec.Command("/bin/echo", "ok"))
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("output = %q, %v", out, err)
	}
}
