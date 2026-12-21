package integration

import (
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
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
	const task = "Implement the failing ticket."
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
	terminal.typeKeys(t, "\x12")
	pollUntil(t, func() bool { return listedWorkers(h)[0].LatestRequestID != first.RequestID })
	retried := listedWorkers(h)[0].LatestRequestID
	if result := cliJSON[testRequest](h, "wait", retried); result.Status != "failed" || !strings.Contains(result.Error, "session/prompt failed") {
		t.Fatalf("retried request = %+v", result)
	}
	if status := cliJSON[failedRequestStatus](h, "status", first.RequestID); status.CanRetry {
		t.Fatalf("a superseded failure still offers a retry: %+v", status)
	}

	// The CLI can see the failed retry before the TUI receives its update.
	// Wait for the retried request itself to be displayed as failed.
	terminal.expect(h.context, t, "User · failed")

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
