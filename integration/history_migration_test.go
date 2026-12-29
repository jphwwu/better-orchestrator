package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"golang.org/x/sys/unix"
)

const combinedHistoryBuild = "96f0770e1a7fd73c45cc53642a7bb82c82b8224c"

// Drive the real service of the pinned build without sockets or an installed
// runtime. Only a test entry point is added to its archived sources.
func TestMigrateCombinedHistoryFromPreviousBuild(t *testing.T) {
	old, err := buildDeliveryRevision("history", combinedHistoryBuild)
	if err != nil {
		if strings.Contains(err.Error(), "git archive") {
			t.Skipf("checkout lacks the previous build: %v", err)
		}
		t.Fatal(err)
	}
	source := filepath.Join(filepath.Dir(old), "history-source")
	driver, err := os.ReadFile("testdata/history_v1_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "internal/core/history_fixture_test.go"), driver, 0600); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(t.TempDir(), "history-fixture")
	build := exec.Command("go", "test", "-trimpath", "-c", "-o", fixture, "./internal/core")
	build.Dir = source
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build old service: %v\n%s", err, output)
	}

	dir, repo := t.TempDir(), t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, context: t.Context(), repo: repo}
	gitInCheckout(h, repo, "init", "-q")
	commitInitialFile(h)
	run := func(read string) {
		cmd := exec.Command(fixture, "-test.run=^TestHistoryFixture$", "-test.timeout=45s")
		cmd.Env = append(os.Environ(), "HISTORY_FIXTURE="+dir, "FIXTURE_REPO="+repo, "READ_MIGRATED="+read)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("previous service: %v\n%s", err, output)
		}
	}
	run("")
	stage, err := os.MkdirTemp(dir, ".history-stage-")
	if err != nil {
		t.Fatal(err)
	}
	// Both binaries must take the same service lock before any migration.
	lock, err := os.OpenFile(filepath.Join(dir, "service.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	for _, binary := range []string{old, suiteBinary} {
		ctx, cancel := context.WithTimeout(t.Context(), eventDeadline)
		cmd := exec.CommandContext(ctx, binary, "serve")
		cmd.Env = append(os.Environ(), "BETTER_ORCHESTRATOR_STATE_DIR="+dir)
		out, err := cmd.CombinedOutput()
		cancel()
		if err == nil || !strings.Contains(string(out), "lock orchestrator service") {
			t.Fatalf("unexpected start with held lock: %s (%v)", out, err)
		}
	}
	originals := map[string][]byte{}
	paths, err := filepath.Glob(filepath.Join(dir, "request_*.json"))
	if err != nil || len(paths) != 3 {
		t.Fatalf("original records = %v, %v", paths, err)
	}
	var writer core.Worker
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		originals[filepath.Base(path)] = data
		var record struct {
			Worker  core.Worker
			Request core.Request
		}
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		if record.Request.Task == "undelivered" {
			writer = record.Worker
		}
	}
	if writer.Worktree == nil || writer.NativeSessionID == "" {
		t.Fatalf("missing checkout or session: %+v", writer)
	}
	marker := filepath.Join(writer.Worktree.Path, "unsaved")
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	probe := func(binary string) string {
		cmd := exec.Command(binary, "serve", "--check-history")
		cmd.Env = append(os.Environ(), "BETTER_ORCHESTRATOR_STATE_DIR="+dir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("history check: %v\n%s", err, out)
		}
		return string(out)
	}
	backup := filepath.Join(dir, "history-v1-backup")
	if out := probe(suiteBinary); !strings.Contains(out, backup) {
		t.Fatalf("missing migration notice: %s", out)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("probe wrote backup: %v", err)
	}
	if _, err := os.Stat(stage); err != nil {
		t.Fatalf("a losing start or a probe removed the active stage: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), eventDeadline)
		service, err := core.NewService(ctx, dir, "", "")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		snapshot := service.Snapshot()
		delivery, err := service.WaitAnyBundle(ctx, "owner-writing", "", 0)
		cancel()
		service.WaitForShutdown()
		if _, err := os.Stat(stage); !os.IsNotExist(err) {
			t.Fatalf("stale stage survived restart: %v", err)
		}
		if err != nil || !delivery.Repeat || len(delivery.Statuses) != 1 || delivery.Statuses[0].RequestID != writer.LatestRequestID || delivery.Statuses[0].Reply != "done" {
			t.Fatalf("delivery = %+v, %v", delivery, err)
		}
		if len(snapshot.Requests) != 3 || len(snapshot.Workers) != 2 || len(snapshot.HistoryProblems) != 0 {
			t.Fatalf("snapshot = %+v", snapshot)
		}
		for _, w := range snapshot.Workers {
			if w.OwnerID != "owner-"+w.Role || w.OwnerLabel != "Fixture" || w.NativeSessionID == "" {
				t.Fatalf("worker = %+v", w)
			}
			if w.ID == writer.ID && (w.NativeSessionID != writer.NativeSessionID || w.Worktree == nil || *w.Worktree != *writer.Worktree || len(w.RequestIDs) != 2) {
				t.Fatalf("writer changed: %+v", w)
			}
		}
		if readFile(t, marker) != "keep" || gitInCheckout(h, writer.Worktree.Path, "branch", "--show-current") != writer.Worktree.Branch {
			t.Fatal("writer lost worktree or branch")
		}
		for name, data := range originals {
			if got, err := os.ReadFile(filepath.Join(backup, name)); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("backup of %s: %v", name, err)
			}
		}
		if out := probe(suiteBinary); out != "Every record restores.\n" {
			t.Fatalf("after migration: %s", out)
		}
	}
	run("yes")
	if out := probe(old); strings.Count(out, "request and worker identities do not match") != 3 {
		t.Fatalf("previous check = %s", out)
	}
	if out := probe(suiteBinary); !strings.Contains(out, backup+"-2") {
		t.Fatalf("missing second migration notice: %s", out)
	}
	ctx, cancel := context.WithCancel(t.Context())
	service, err := core.NewService(ctx, dir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	snapshot := service.Snapshot()
	cancel()
	service.WaitForShutdown()
	if len(snapshot.Requests) != 4 || len(snapshot.Workers) != 3 || len(snapshot.HistoryProblems) != 0 {
		t.Fatalf("second upgrade = %+v", snapshot)
	}
	for name, data := range originals {
		if got, err := os.ReadFile(filepath.Join(backup, name)); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("first backup of %s changed: %v", name, err)
		}
	}
	files, err := os.ReadDir(backup + "-2")
	if err != nil || len(files) != 1 || !strings.Contains(readFile(t, filepath.Join(backup+"-2", files[0].Name())), "after downgrade") {
		t.Fatalf("second backup = %v, %v", files, err)
	}
}
