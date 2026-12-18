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

func TestCodexWorkerWhoseProviderStaysSilentIsStalledUntilTheConversationConfirmsIt(t *testing.T) {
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
	// A runtime that starts slowly on a busy machine can still report a late
	// startup event after the first stall; that event ends the stall (it is
	// "until the next event"), and the request stalls again two seconds later.
	// The status then belongs to the next stall, so the wait is repeated. A
	// status that never shows the stall fails after the last attempt.
	var stalled core.CoordinatorRequest
	var status core.CoordinatorRequest
	for attempt := 1; ; attempt++ {
		stalled = stalledWait(t, harness, "wait", receipt.RequestID)
		if stalled.Status != "working" || stalled.Stalled == nil || stalled.Stalled.LimitSeconds != 2 || stalled.Stalled.Seconds < 2 {
			t.Fatalf("stalled wait = %q with stall %+v", stalled.Status, stalled.Stalled)
		}
		status = cliJSON[core.CoordinatorRequest](harness, "status", receipt.RequestID)
		if status.Stalled != nil {
			break
		}
		if attempt == 5 {
			t.Fatalf("status of a stalled request has no stall: %+v", status)
		}
	}

	// Without the ack the next wait returns the same stall again.
	if stalled.AckID == "" {
		t.Fatalf("stalled wait has no ack_id: %+v", stalled)
	}
	if again := stalledWait(t, harness, "wait", receipt.RequestID); again.AckID != stalled.AckID {
		t.Fatalf("second wait = ack %q, want the stall again under %q", again.AckID, stalled.AckID)
	}
	// With it the next wait blocks.
	confirmed := cliJSON[core.CoordinatorRequest](harness, "wait", receipt.RequestID, "--timeout", "1", "--ack", stalled.AckID)
	if !confirmed.WaitTimedOut || confirmed.Stalled == nil {
		t.Fatalf("wait with the ack during the same stall = timed out %v, stall %+v", confirmed.WaitTimedOut, confirmed.Stalled)
	}

	release()
	result := cliJSON[testRequest](harness, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != reply {
		t.Fatalf("want the reply once the provider answers, got %+v", result)
	}
}
