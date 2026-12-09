package integration

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// stalledWait runs a JSON wait that should return a stall and decodes it.
func stalledWait(t *testing.T, h *harness, args ...string) core.CoordinatorRequest {
	t.Helper()
	stdout, stderr, err := cliOutput(h, args...)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("CLI %v = %v, want exit code 3\n%s%s", args, err, stdout, stderr)
	}

	var status core.CoordinatorRequest
	if err := json.Unmarshal([]byte(stdout), &status); err != nil {
		t.Fatalf("decode CLI %v: %v\n%s", args, err, stdout)
	}
	return status
}

func TestCodexWorkerWhoseProviderStaysSilentIsStalledOncePerConversation(t *testing.T) {
	// The silence display is off: the stall runs on its own clock.
	t.Setenv("BETTER_ORCHESTRATOR_SILENCE_THRESHOLD", "0")
	t.Setenv("BETTER_ORCHESTRATOR_STALL_LIMIT", "2s")
	wait, release := holdUntilReleased(t)
	harness := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		wait()
		scriptedReply(w, r)
	}))
	// The handler must let go before the harness closes the model server.
	defer release()

	receipt := cliJSON[testReceipt](harness, "start", "--repo", harness.repo, "--task", "Review this repository.")
	stalled := stalledWait(t, harness, "wait", receipt.RequestID)
	if stalled.Status != "working" || stalled.Stalled == nil || stalled.Stalled.LimitSeconds != 2 || stalled.Stalled.Seconds < 2 {
		t.Fatalf("stalled wait = %q with stall %+v", stalled.Status, stalled.Stalled)
	}
	status := cliJSON[core.CoordinatorRequest](harness, "status", receipt.RequestID)
	if status.Stalled == nil {
		t.Fatalf("status of a stalled request has no stall: %+v", status)
	}

	// The same stall reaches the conversation once: the next wait blocks.
	again := cliJSON[core.CoordinatorRequest](harness, "wait", receipt.RequestID, "--timeout", "1")
	if !again.WaitTimedOut || again.Stalled == nil {
		t.Fatalf("second wait during the same stall = timed out %v, stall %+v", again.WaitTimedOut, again.Stalled)
	}

	release()
	result := cliJSON[testRequest](harness, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != reply {
		t.Fatalf("want the reply once the provider answers, got %+v", result)
	}
}
