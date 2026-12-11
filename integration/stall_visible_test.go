package integration

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// heldModel starts a harness whose model provider accepts every request and
// stays silent until the test releases it.
func heldModel(t *testing.T) (*harness, func()) {
	t.Helper()
	wait, release := holdUntilReleased(t)
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		wait()
		scriptedReply(w, r)
	}))

	// The handler must let go before the harness closes the model server.
	t.Cleanup(release)
	return h, release
}

// exitCode is the exit code of a failed CLI call, or -1.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func waitUntilStalled(t *testing.T, h *harness, requestID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	pollUntilContext(t, ctx, func() bool {
		return cliJSON[core.CoordinatorRequest](h, "status", requestID).Stalled != nil
	})
}

func TestWaitReplyReturnsWhenTheRequestStallsAndWaitsAgainAfterwards(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_SILENCE_THRESHOLD", "0")
	t.Setenv("BETTER_ORCHESTRATOR_STALL_LIMIT", "2s")
	h, release := heldModel(t)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Review this repository.")
	started := time.Now()
	stdout, stderr, err := cliOutput(h, "wait", receipt.RequestID, "--reply")
	if exitCode(err) != 3 || stdout != "" {
		t.Fatalf("wait --reply on a stalled request = exit %d (%v), stdout %q, stderr %q; want exit 3 and no reply", exitCode(err), err, stdout, stderr)
	}
	if time.Since(started) > 30*time.Second {
		t.Fatalf("wait --reply returned after %v, want within the stall limit", time.Since(started))
	}
	_, ack, _ := strings.Cut(stderr, "--ack ")
	ack, _, _ = strings.Cut(ack, " ")
	if strings.Count(strings.TrimSpace(stderr), "\n") != 0 || !strings.Contains(stderr, receipt.RequestID) || !strings.Contains(stderr, "stalled") ||
		!strings.Contains(stderr, "limit 2 s") || !strings.Contains(stderr, "wait again") || !strings.HasPrefix(ack, "ack_") {
		t.Fatalf("stall message = %q, want one line with request, stall, limit, next steps and the ack ID", stderr)
	}

	// Without the ack the next wait --reply returns the stall again.
	if _, again, err := cliOutput(h, "wait", receipt.RequestID, "--reply"); exitCode(err) != 3 || !strings.Contains(again, "--ack "+ack) {
		t.Fatalf("wait --reply without the ack = exit %d (%v), stderr %q; want the same stall", exitCode(err), err, again)
	}
	// With it a later wait --reply waits.
	_, stderr, err = cliOutput(h, "wait", receipt.RequestID, "--reply", "--timeout", "1", "--ack", ack)
	if exitCode(err) != 1 || !strings.Contains(stderr, "still running") {
		t.Fatalf("wait --reply with the ack = exit %d (%v), stderr %q; want it to wait and time out", exitCode(err), err, stderr)
	}
	// The stall stays visible for whoever did not read it.
	if cliJSON[core.CoordinatorRequest](h, "status", receipt.RequestID).Stalled == nil {
		t.Fatal("status no longer shows the stall")
	}

	release()
	stdout, stderr, err = cliOutput(h, "wait", receipt.RequestID, "--reply")
	if err != nil || stdout != reply {
		t.Fatalf("wait --reply after the answer = %q, %v, %s; want the reply", stdout, err, stderr)
	}
}

func TestWaitReplyWithItsOwnStallLimitReturnsAfterThatSilence(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_SILENCE_THRESHOLD", "0")
	t.Setenv("BETTER_ORCHESTRATOR_STALL_LIMIT", "1h")
	h, _ := heldModel(t)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Review this repository.")
	_, stderr, err := cliOutput(h, "wait", receipt.RequestID, "--reply", "--stall", "2s")
	if exitCode(err) != 3 || !strings.Contains(stderr, "limit 2 s") {
		t.Fatalf("wait --reply --stall 2s = exit %d (%v), stderr %q; want the stall exit with the wait's limit", exitCode(err), err, stderr)
	}
}

func TestWaitOnTwoStalledRequestsReturnsTheFirstAndListsTheOtherUnderOneAck(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_SILENCE_THRESHOLD", "0")
	t.Setenv("BETTER_ORCHESTRATOR_STALL_LIMIT", "2s")
	h, _ := heldModel(t)

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Review this repository.")
	second := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Review the tests.")
	waitUntilStalled(t, h, first.RequestID)
	waitUntilStalled(t, h, second.RequestID)

	result := stalledWait(t, h, "wait", first.RequestID, second.RequestID)
	if result.RequestID != first.RequestID || result.Stalled == nil {
		t.Fatalf("main result = %q with stall %+v, want the first request", result.RequestID, result.Stalled)
	}
	if len(result.AlsoStalled) != 1 || result.AlsoStalled[0].RequestID != second.RequestID ||
		result.AlsoStalled[0].WorkerID != second.WorkerID || result.AlsoStalled[0].Since.IsZero() {
		t.Fatalf("also_stalled = %+v, want the second request", result.AlsoStalled)
	}

	// The ack confirms both episodes.
	again := cliJSON[core.CoordinatorRequest](h, "wait", first.RequestID, second.RequestID, "--timeout", "1", "--ack", result.AckID)
	if !again.WaitTimedOut || len(again.AlsoStalled) != 0 {
		t.Fatalf("next wait = timed out %v, also_stalled %+v; want it to block", again.WaitTimedOut, again.AlsoStalled)
	}
}

func TestListShowsTheSilenceOfAWorkingRequestBelowItsStallLimit(t *testing.T) {
	silenceAfterTwoSeconds(t)
	t.Setenv("BETTER_ORCHESTRATOR_STALL_LIMIT", "1h")
	h, _ := heldModel(t)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Review this repository.")
	waitForSilence(t, h, receipt.WorkerID)

	list := cliJSON[struct {
		Workers []struct {
			ID           string             `json:"id"`
			ModelSilence *core.ModelSilence `json:"model_silence"`
			Stalled      *core.Stall        `json:"stalled"`
		} `json:"workers"`
	}](h, "list")
	for _, worker := range list.Workers {
		if worker.ID != receipt.WorkerID {
			continue
		}
		if worker.ModelSilence == nil || worker.ModelSilence.Seconds < 1 || worker.Stalled != nil {
			t.Fatalf("list entry = silence %+v, stall %+v; want a silence and no stall", worker.ModelSilence, worker.Stalled)
		}
		return
	}
	t.Fatalf("list has no worker %s: %+v", receipt.WorkerID, list)
}
