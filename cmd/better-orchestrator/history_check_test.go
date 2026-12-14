package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeCheckHistoryNamesSkippedRecordsWithoutStartingAService(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", state)
	// The state directory of a service is private.
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "request_BROKEN.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := runHistoryCheck(context.Background(), &out)

	if err != nil || !strings.Contains(out.String(), "request_BROKEN.json") {
		t.Fatalf("check = %v, output %q", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(state, "service.pid")); !os.IsNotExist(err) {
		t.Fatalf("the check started a service: %v", err)
	}
}

func TestServeCheckHistoryFailsWhenAStartWouldFail(t *testing.T) {
	notADirectory := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(notADirectory, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", notADirectory)

	var out bytes.Buffer
	err := runHistoryCheck(context.Background(), &out)

	if !errors.Is(err, errReported) || !strings.Contains(out.String(), "would fail") {
		t.Fatalf("check = %v, output %q", err, out.String())
	}
}

func TestServeTakesOnlyTheHistoryCheckOption(t *testing.T) {
	if err := run(context.Background(), []string{"serve", "--other"}); err == nil || errors.Is(err, errReported) {
		t.Fatalf("serve --other = %v, want a usage error", err)
	}
}

func TestServeCheckHistoryAnnouncesMigrationWithoutWriting(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", state)
	record := []byte(`{"worker":{"id":"worker_old","role":"read-only"},"request":{"worker_id":"worker_old","request_id":"request_old","status":"completed"}}`)
	file := filepath.Join(state, "request_old.json")
	if err := os.WriteFile(file, record, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := runHistoryCheck(t.Context(), &out)
	want := "Every record restores.\nThe next service start will migrate the history and back up the original records to " + filepath.Join(state, "history-v1-backup") + ".\n"
	if err != nil || out.String() != want {
		t.Fatalf("history check = %q, %v", out.String(), err)
	}
	entries, err := os.ReadDir(state)
	if err != nil || len(entries) != 1 {
		t.Fatalf("directory changed: %v, %v", entries, err)
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, record) {
		t.Fatalf("original changed: %q, %v", got, err)
	}
}
