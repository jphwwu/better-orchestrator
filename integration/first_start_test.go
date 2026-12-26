package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A first start on a Codex CLI that exits at once ends visibly, names the next
// step and is not started again by the service.
func TestFirstStartOnACodexCLIThatExitsShowsTheNextStepAndDoesNotRestart(t *testing.T) {
	directory := t.TempDir()
	starts := filepath.Join(directory, "starts")
	binary := filepath.Join(directory, "codex")
	script := "#!/bin/sh\ncase \"$1\" in\napp-server) echo start >>'" + starts + "'; exit 2 ;;\n*) echo 'Logged in' ;;\nesac\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", binary)
	h := newHarness(t, http.NotFoundHandler())

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Summarize the README.")
	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "failed" || !strings.Contains(status.Error, "check codex --version and update it") {
		t.Fatalf("first request = %s (%s), want a failure with the next step", status.Status, status.Error)
	}
	if data, err := os.ReadFile(starts); err != nil || string(data) != "start\n" {
		t.Fatalf("Codex starts = %q, %v; want exactly one", data, err)
	}
}
