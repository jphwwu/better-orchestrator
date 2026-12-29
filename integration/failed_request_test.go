package integration

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func waitForOpenCodeRetryRelease(checkout string) error {
	path := filepath.Join(checkout, releaseOpenCodeRetry)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(eventDeadline)
	defer deadline.Stop()
	for {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			return fmt.Errorf("OpenCode retry fixture did not receive %s", releaseOpenCodeRetry)
		}
	}
}

const (
	failedOpenCodeTask   = "Implement the failing ticket."
	holdOpenCodeRetry    = ".hold-opencode-retry"
	releaseOpenCodeRetry = ".release-opencode-retry"
	openCodeRetryFailure = "RetryFixtureFailure"
)

type failedRequestStatus struct {
	Status   string `json:"status"`
	Error    string `json:"error"`
	CanRetry bool   `json:"can_retry"`
}

type listedWorker struct {
	ID              string `json:"id"`
	LatestRequestID string `json:"latest_request_id"`
	Model           string `json:"model"`
}

func listedWorkers(h *harness) []listedWorker {
	h.t.Helper()
	return cliJSON[struct{ Workers []listedWorker }](h, "list").Workers
}

func TestFailedOpenCodeRequestIsMarkedRetriedAndRestartedWithAnotherModel(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	h := newOpenCodeFixture(t)
	const task = failedOpenCodeTask
	first := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--model", "openai/broken-model", "--task", task)
	if result := cliJSON[testRequest](h, "wait", first.RequestID); result.Status != "failed" || !strings.Contains(result.Error, "session/prompt failed") {
		t.Fatalf("first request = %+v", result)
	}

	// The coordinating agent sees the cause and that a retry is possible.
	if status := cliJSON[failedRequestStatus](h, "status", first.RequestID); !status.CanRetry || !strings.Contains(status.Error, "session/prompt failed") {
		t.Fatalf("status = %+v", status)
	}

	terminal := openTerminal(h)
	terminal.expect(h.context, t, "✕ Request failed")
	terminal.expect(h.context, t, "session/prompt")
	terminal.expect(h.context, t, ctrlLabel("R")+" retry")

	// Retry runs the same task again; the unchanged model fails again.
	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, holdOpenCodeRetry), "")
	beforeRetry := len(terminal.contents())
	terminal.typeKeys(t, "\x12")
	terminal.expectAfter(h.context, t, beforeRetry, "User · working")
	retried := listedWorkers(h)[0].LatestRequestID
	if retried == first.RequestID {
		t.Fatal("retry did not record a new request")
	}
	if status := cliJSON[failedRequestStatus](h, "status", retried); status.Status != "working" {
		t.Fatalf("retry was not held while the TUI showed it working: %+v", status)
	}
	beforeFailure := len(terminal.contents())
	func() {
		// Hold this test's TUI while the service publishes the failure.
		if err := terminal.process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatalf("pause fixture TUI: %v", err)
		}
		defer func() {
			if err := terminal.process.Signal(syscall.SIGCONT); err != nil {
				t.Errorf("resume fixture TUI: %v", err)
			}
		}()
		writeOpenCodeFixtureFile(t, filepath.Join(h.repo, releaseOpenCodeRetry), "")
		if result := cliJSON[testRequest](h, "wait", retried); result.Status != "failed" ||
			!strings.Contains(result.Error, "session/prompt failed") || !strings.Contains(result.Error, openCodeRetryFailure) {
			t.Fatalf("retried request = %+v", result)
		}
		if strings.Contains(terminal.contents(), openCodeRetryFailure) {
			t.Fatal("the fixture TUI refreshed before it was resumed")
		}
	}()
	if status := cliJSON[failedRequestStatus](h, "status", first.RequestID); status.CanRetry {
		t.Fatalf("a superseded failure still offers a retry: %+v", status)
	}

	// The CLI can see the failed retry before the TUI receives its update.
	// Only the latest failed request shows its cause in the failure banner.
	terminal.expectAfter(h.context, t, beforeFailure, openCodeRetryFailure)

	// Restart with another model asks for provider/model and reruns the task.
	terminal.typeKeys(t, "\x1b[19~")
	terminal.expect(h.context, t, "Restart failed request")
	terminal.expect(h.context, t, task)
	terminal.typeKeys(t, "\x15openai/reviewer\r")
	terminal.expect(h.context, t, "Request restarted")
	pollUntil(t, func() bool { return listedWorkers(h)[0].LatestRequestID != retried })
	restarted := listedWorkers(h)[0].LatestRequestID
	result := cliJSON[testRequest](h, "wait", restarted)
	if result.Status != "completed" || !strings.HasSuffix(strings.Split(result.Reply, " [config:")[0], "New request:\n"+task) ||
		!strings.Contains(result.Reply, "model=openai/reviewer") {
		t.Fatalf("restarted request = %+v", result)
	}
	if got := listedWorkers(h)[0].Model; got != "openai/reviewer" {
		t.Fatalf("worker model = %q", got)
	}
}

func TestFailedCodexRequestRestartsWithAnotherModelInTheSameWorker(t *testing.T) {
	h := newSessionFixture(t)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", reportModelTask,
		"--model", "fixture-model", "--effort", "low")
	expectWorkerTurnSettings(h, worker, "fixture-model/low")

	failed := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", reportModelTask,
		"--model", "unsupported-fixture-model")
	if result := cliJSON[testRequest](h, "wait", failed.RequestID); result.Status != "failed" || !strings.Contains(result.Error, "unsupported Codex model") {
		t.Fatalf("failed request = %+v", result)
	}
	if status := cliJSON[failedRequestStatus](h, "status", failed.RequestID); !status.CanRetry {
		t.Fatalf("status = %+v", status)
	}

	terminal := openTerminalAt(h, 30, 120)
	terminal.expect(h.context, t, "✕ Request failed")
	terminal.typeKeys(t, "\x1b[19~")
	terminal.expect(h.context, t, "Restart failed request")
	terminal.expect(h.context, t, "Next fixture-model · low")
	terminal.typeKeys(t, "\x1b[B")
	terminal.expect(h.context, t, "Next other-fixture-model · low")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Request restarted")

	pollUntil(t, func() bool { return listedWorkers(h)[0].LatestRequestID != failed.RequestID })
	listed := listedWorkers(h)[0]
	expectWorkerTurnSettings(h, testReceipt{WorkerID: worker.WorkerID, RequestID: listed.LatestRequestID}, "other-fixture-model/low")
	if len(listedWorkers(h)) != 1 || listed.ID != worker.WorkerID {
		t.Fatalf("the restart replaced the worker: %+v", listedWorkers(h))
	}
}

func TestSuccessfulRetryKeepsTheOldFailureUnreadInTheTUI(t *testing.T) {
	var succeed atomic.Bool
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !succeed.Load() && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/responses") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Intentional fixture failure.","type":"invalid_request_error"}}`))
			return
		}
		scriptedReply(w, r)
	}))

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Inspect this repository.")
	if result := cliJSON[core.CoordinatorRequest](h, "wait", first.RequestID); result.Status != "failed" || result.ResultRead {
		t.Fatalf("first request = %+v, want an unread failure", result)
	}
	terminal := openTerminalAt(h, 28, 80)
	terminal.expect(h.context, t, ctrlLabel("R")+" retry")
	succeed.Store(true)
	terminal.typeKeys(t, "\x12")
	terminal.expect(h.context, t, "1 older failure")
	terminal.expect(h.context, t, "◐ completed")

	latest := listedWorkers(h)[0].LatestRequestID
	if latest == first.RequestID {
		t.Fatal("retry did not record a new request")
	}
	terminal.typeKeys(t, "\x1bOR") // F3
	pollUntil(t, func() bool {
		return cliJSON[core.CoordinatorRequest](h, "status", first.RequestID).ResultRead
	})
	if result := cliJSON[core.CoordinatorRequest](h, "status", latest); result.Status != "completed" || result.ResultRead || result.Reply != reply {
		t.Fatalf("latest request = %+v, want the unread successful retry", result)
	}
}

// ctrlLabel is how the TUI writes a Control shortcut on this operating system.
func ctrlLabel(letter string) string {
	if runtime.GOOS == "darwin" {
		return "⌃" + letter
	}

	return "Ctrl+" + letter
}
