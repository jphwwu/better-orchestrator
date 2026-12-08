package integration

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// resetConnection drops the model request with a TCP reset, as a lost
// network connection does.
func resetConnection(w http.ResponseWriter) {
	connection, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		panic(err)
	}
	if tcp, ok := connection.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0)
	}
	_ = connection.Close()
}

// limitCodexRetries keeps Codex's own reconnect attempts short so the test
// does not wait through its default backoff.
func limitCodexRetries(t *testing.T, h *harness, streamRetries int) {
	t.Helper()
	config, err := os.OpenFile(filepath.Join(filepath.Dir(h.repo), "codex", "config.toml"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()

	// The harness configuration ends inside the scripted provider's table.
	settings := "request_max_retries = 0\nstream_max_retries = " + strconv.Itoa(streamRetries) + "\n"
	if _, err := config.WriteString(settings); err != nil {
		t.Fatal(err)
	}
}

func TestCodexRequestFailsWithTheCauseWhenTheModelConnectionStaysDown(t *testing.T) {
	harness := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resetConnection(w)
	}))
	limitCodexRetries(t, harness, 1)

	receipt := cliJSON[testReceipt](harness, "start", "--repo", harness.repo, "--task", "Review this repository.")
	result := cliJSON[testRequest](harness, "wait", receipt.RequestID)
	if result.Status != "failed" || !strings.Contains(result.Error, "lost the connection to the model provider") ||
		!strings.Contains(result.Error, "stream disconnected") {
		t.Fatalf("want a failed request that names the lost connection, got %+v", result)
	}

	// The worker stays usable: a follow-up runs and reports the same cause.
	followUp := cliJSON[testReceipt](harness, "submit", "--worker", receipt.WorkerID, "--task", "Try again.")
	if result := cliJSON[testRequest](harness, "wait", followUp.RequestID); result.Status != "failed" ||
		!strings.Contains(result.Error, "lost the connection to the model provider") {
		t.Fatalf("follow-up after a lost connection = %+v", result)
	}
}

func TestCodexWorkerShowsReconnectingAndCompletesWhenTheConnectionReturns(t *testing.T) {
	var requests atomic.Int32
	release := make(chan struct{})
	harness := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			resetConnection(w)
			return
		}
		<-release
		scriptedReply(w, r)
	}))
	limitCodexRetries(t, harness, 2)
	// Cleanups run in reverse order, so a failed test unblocks the model
	// handler before the harness closes the model server.
	var releaseOnce sync.Once
	releaseModel := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseModel)

	receipt := cliJSON[testReceipt](harness, "start", "--repo", harness.repo, "--task", "Review this repository.")
	activity := func() string {
		list := cliJSON[struct {
			Workers []struct {
				ID             string `json:"id"`
				LatestActivity string `json:"latest_activity"`
			} `json:"workers"`
		}](harness, "list")
		for _, worker := range list.Workers {
			if worker.ID == receipt.WorkerID {
				return worker.LatestActivity
			}
		}
		return ""
	}
	pollUntil(t, func() bool { return strings.Contains(activity(), "Reconnecting to the model provider (1/2)") })
	releaseModel()

	result := cliJSON[testRequest](harness, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != reply {
		t.Fatalf("want the reply after the reconnect, got %+v", result)
	}
	if current := activity(); strings.Contains(current, "Reconnecting") {
		t.Fatalf("the worker still shows a reconnect after completing: %q", current)
	}
}
