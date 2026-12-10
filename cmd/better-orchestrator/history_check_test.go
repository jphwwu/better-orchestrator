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
