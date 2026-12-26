package runtimeowner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestTemporaryCleanupResumesAfterMarkersAreRemoved(t *testing.T) {
	dir, attempt, temporary := temporaryAttempt(t)
	marker := filepath.Join(temporary, "sandbox")
	if err := Settle(t.Context(), dir, []string{attempt.ID()}); err != nil {
		t.Fatal(err)
	}
	// The first cleanup crashed after clearing a marker. Retrying process
	// recovery must leave it missing, then collection can finish.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := Settle(t.Context(), dir, []string{attempt.ID()}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery rebuilt a retired marker: %v", err)
	}
	allow := false
	eligible := func() bool { return allow }
	if err := Collect(t.Context(), dir, eligible); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(temporary); err != nil {
		t.Fatalf("directory disappeared while the result was undelivered: %v", err)
	}

	allow = true
	var concurrent sync.WaitGroup
	for range 2 {
		concurrent.Go(func() {
			if err := Collect(t.Context(), dir, eligible); err != nil {
				t.Error(err)
			}
		})
	}
	concurrent.Wait()
	for _, path := range []string{temporary, recordPath(dir, attempt.ID())} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived repeated collection: %v", path, err)
		}
	}
}

func TestTemporaryCleanupPreservesBusyAndReplacedDirectories(t *testing.T) {
	dir, attempt, temporary := temporaryAttempt(t)
	if err := Settle(t.Context(), dir, []string{attempt.ID()}); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(temporary, "sentinel")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	unused := func() bool { return true }
	checkTemporaryAccess = func(context.Context, string) error { return errors.New("open file") }
	if err := Collect(t.Context(), dir, unused); err == nil || !strings.Contains(err.Error(), "open file") {
		t.Fatalf("collect while occupied = %v", err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep" {
		t.Fatalf("occupied directory changed: %q, %v", data, err)
	}

	original := temporary + "-original"
	if err := os.Rename(temporary, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(temporary, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinel, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Collect(t.Context(), dir, unused); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("collect with foreign marker = %v", err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "foreign" {
		t.Fatalf("foreign directory changed: %q, %v", data, err)
	}
}

func temporaryAttempt(t *testing.T) (string, *Attempt, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(canonicalDir(t), "better-orchestrator-codex-fixture")
	marker := Marker{Writable: filepath.Join(path, "sandbox"), Protected: filepath.Join(path, "escalated")}
	if err := os.MkdirAll(marker.Writable, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(marker.Protected, 0o700); err != nil {
		t.Fatal(err)
	}
	withFinder(t, &fakeFinder{}, nil)
	previous := checkTemporaryAccess
	checkTemporaryAccess = func(context.Context, string) error { return nil }
	t.Cleanup(func() { checkTemporaryAccess = previous })
	attempt, err := BeginWithTemporary(dir, "codex", &marker, path)
	if err != nil {
		t.Fatal(err)
	}
	record, err := readRecord(dir, attempt.ID())
	if err != nil {
		t.Fatal(err)
	}
	record.Service = exitedService(t)
	if err := writeRecord(dir, record); err != nil {
		t.Fatal(err)
	}
	return dir, attempt, path
}
