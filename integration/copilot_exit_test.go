package integration

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCopilotWorkerContinuesAfterItsProcessExitsAndClosesCleanly(t *testing.T) {
	binary := copilotSuiteBinary(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range copilottest.Environment(executable) {
		t.Setenv(name, value)
	}
	log := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv(copilottest.LogVariable, log)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	h := inClaudeConversation(newHarnessOf(t, http.NotFoundHandler(), binary), deliveryOwnerSession)

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "copilot", "--model", "gpt-6.2-sol", "--task", "Read the code.")
	if status := cliJSON[core.RequestStatus](h, "wait", first.RequestID); status.Status != "completed" {
		t.Fatalf("first request = %s (%s)", status.Status, status.Error)
	}
	starts := fakeStarts(t, log, first.WorkerID)
	if len(starts) != 1 {
		t.Fatalf("Copilot processes = %v, want one", starts)
	}
	if err := syscall.Kill(starts[0], syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool { return errors.Is(syscall.Kill(starts[0], 0), syscall.ESRCH) })

	next := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", "Continue.")
	if status := cliJSON[core.RequestStatus](h, "wait", next.RequestID); status.Status != "completed" {
		t.Fatalf("follow-up = %s (%s)", status.Status, status.Error)
	}
	starts = fakeStarts(t, log, first.WorkerID)
	if len(starts) != 2 {
		t.Fatalf("Copilot processes = %v, want two", starts)
	}
	var prompts []string
	for _, line := range fakeLog(t, log) {
		var entry struct {
			Method string
			Params struct {
				Prompt []struct{ Text string }
			}
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Method == "session/prompt" && len(entry.Params.Prompt) == 1 &&
			entry.Params.Prompt[0].Text != copilottest.PolicyCommand {
			prompts = append(prompts, entry.Params.Prompt[0].Text)
		}
	}
	if len(prompts) != 2 || !strings.Contains(prompts[1], "Read the code.") || !strings.HasSuffix(prompts[1], "Continue.") {
		t.Fatalf("prompts = %q, want one follow-up carrying the earlier request", prompts)
	}

	if err := syscall.Kill(starts[1], syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	cliJSON[core.CloseResult](h, "close", first.WorkerID, "--wait")
	if err := syscall.Kill(starts[1], 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("replacement process after close: %v, want gone", err)
	}
	home := filepath.Join(h.stateDir, "copilot-home", first.WorkerID)
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Copilot home after close: %v, want removed", err)
	}
}
