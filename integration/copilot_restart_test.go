package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A service crash and restart restores a read-only Copilot worker's session
// with session/load, once the worker's previous Copilot process is gone: its
// guard ends it with the service, even a Copilot that ignores the end of its
// input. The replay enters no request, and the first prompt after the load
// carries no excerpts.
func TestCopilotWorkerRestoresItsSessionAfterAServiceCrash(t *testing.T) {
	binary := copilotSuiteBinary(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "fake.log")
	for name, value := range copilottest.Environment(executable) {
		t.Setenv(name, value)
	}
	t.Setenv(copilottest.LogVariable, log)
	t.Setenv(copilottest.ScenarioVariable, copilottest.IgnoreEOF)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	h := newHarnessOf(t, http.NotFoundHandler(), binary)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "copilot", "--model", "gpt-6.2-sol", "--task", "Read the code.")
	if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "completed" {
		t.Fatalf("first request = %s %q", status.Status, status.Error)
	}
	starts := fakeStarts(t, log, receipt.WorkerID)
	if len(starts) != 1 {
		t.Fatalf("%d Copilot processes before the crash", len(starts))
	}

	h.crash()
	pollUntil(t, func() bool { return syscall.Kill(starts[0], 0) != nil })
	h.startService()

	next := cliJSON[testReceipt](h, "submit", "--worker", receipt.WorkerID, "--task", "Continue.")
	status := cliJSON[core.RequestStatus](h, "wait", next.RequestID, "--tool-groups")
	if status.Status != "completed" || strings.Contains(status.Reply, copilottest.ReplayedText) {
		t.Fatalf("request after the restart = %s %q (%s)", status.Status, status.Reply, status.Error)
	}
	for _, group := range status.ToolGroups {
		if group.ItemID == "replayed-tool" {
			t.Fatalf("the replay entered the request: %+v", status.ToolGroups)
		}
	}

	var loads, prompts []string
	for _, line := range fakeLog(t, log) {
		var entry struct {
			Load    *string `json:"load"`
			Running []int   `json:"running"`
			Method  string  `json:"method"`
			Params  struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if entry.Load != nil {
			if len(entry.Running) != 0 {
				t.Fatalf("session/load ran while earlier Copilot processes still ran: %v", entry.Running)
			}
			loads = append(loads, *entry.Load)
		}
		if entry.Method == "session/prompt" && len(entry.Params.Prompt) == 1 {
			prompts = append(prompts, entry.Params.Prompt[0].Text)
		}
	}
	if len(loads) != 1 {
		t.Fatalf("loads = %v, want the stored session loaded once", loads)
	}
	if last := prompts[len(prompts)-1]; strings.Contains(last, "Read the code.") || !strings.HasSuffix(last, "Continue.") {
		t.Fatalf("the first prompt after the load carries excerpts:\n%s", last)
	}
}

// fakeLog are the lines of the fake Copilot's log.
func fakeLog(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// fakeStarts are the PIDs of the fake Copilot processes of a worker.
func fakeStarts(t *testing.T, log, workerID string) []int {
	t.Helper()
	var pids []int
	for _, line := range fakeLog(t, log) {
		var entry struct {
			Args []string `json:"args"`
			PID  int      `json:"pid"`
			Home string   `json:"home"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Args != nil && filepath.Base(entry.Home) == workerID {
			pids = append(pids, entry.PID)
		}
	}
	return pids
}
