package integration

import (
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	progressCheckTask     = "Ask a question in prose while a build is running."
	progressCheckQuestion = "Should I leave the generated files in place?"
	progressCheckOutput   = "Compiled the first package.\n"
)

func progressCheckHarness(t *testing.T) *harness {
	t.Helper()
	t.Setenv("BETTER_ORCHESTRATOR_STALL_LIMIT", "1s")
	t.Setenv("BETTER_ORCHESTRATOR_SILENCE_THRESHOLD", "0")
	return newSessionFixture(t)
}

func TestSilentToolProgressCheckReachesTUIAndStructuredWait(t *testing.T) {
	h := progressCheckHarness(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	useFlatWorkerList(h)
	terminal := openTerminalAt(h, 30, 120)
	receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", progressCheckTask)
	pending := startWaitAny(owner)
	terminal.expect(h.context, t, "Check progress")
	shownAt := time.Now()
	if delivered := <-pending; delivered.err != nil || !strings.Contains(string(delivered.output), "\"progress_check\"") {
		t.Fatalf("blocking wait --any = %v, %s", delivered.err, delivered.output)
	}
	// The first wait exits at its output boundary. A status read and the
	// open TUI must also leave the episode available to the next receiver.
	loseTargetedDelivery(t, owner, "wait", receipt.RequestID)
	status := cliJSON[core.CoordinatorRequest](owner, "status", receipt.RequestID)
	if status.ProgressCheck == nil || status.AckID != "" || status.Stalled != nil || status.AwaitingAnswer || status.Reply != progressCheckQuestion {
		t.Fatalf("status = %+v, want the free-text question and live check without an ack", status)
	}
	if elapsed := shownAt.Sub(status.ProgressCheck.Since); elapsed < 0 || elapsed > 2*time.Second {
		t.Fatalf("TUI showed the check %s after it became due", elapsed)
	}

	args := []string{"wait", receipt.RequestID, "--tool-groups"}
	first := cliJSON[core.CoordinatorRequest](owner, args...)
	if first.ProgressCheck == nil || first.ProgressCheck.Episode != status.ProgressCheck.Episode || first.AckID == "" ||
		first.Status != "working" || first.Stalled != nil || first.AwaitingAnswer || len(first.Questions) != 0 ||
		len(first.ToolGroups) != 1 || first.ToolGroups[0].Status != "running" || first.ToolGroups[0].Output != progressCheckOutput {
		t.Fatalf("wait = %+v, want the check and the last build output", first)
	}
	second := cliJSON[core.CoordinatorRequest](owner, args...)
	if second.AckID != first.AckID || second.ProgressCheck == nil || second.ProgressCheck.Episode != first.ProgressCheck.Episode {
		t.Fatalf("a second receiver got a different check: %+v", second)
	}
	loseTargetedDelivery(t, owner, "wait", receipt.RequestID, "--ack", first.AckID, "--timeout", "1")
	after := cliJSON[core.CoordinatorRequest](owner, "wait", receipt.RequestID, "--ack", first.AckID, "--timeout", "1")
	if !after.WaitTimedOut || after.AckID != "" || after.ProgressCheck == nil {
		t.Fatalf("wait after ack = %+v, want a timeout with the check still visible for inspection", after)
	}
}

func TestOlderBuildProgressCheckCompatibility(t *testing.T) {
	const previousHead = "2c4d3d5c928a72a31a270a0dd304037c68e822bb"
	previousBinary, err := buildDeliveryRevision("before-progress-checks", previousHead)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("older client", func(t *testing.T) {
		h := progressCheckHarness(t)
		owner := inClaudeConversation(h, deliveryOwnerSession)
		old := withBinary(owner, previousBinary)
		receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", progressCheckTask)
		sent := waitAny(owner)
		if sent.err != nil || !strings.Contains(string(sent.output), "\"progress_check\"") {
			t.Fatalf("new client's wait = %v, %s", sent.err, sent.output)
		}
		if oldWait := waitAny(old, "--debounce", "0"); oldWait.err == nil || !strings.Contains(string(oldWait.output), "cannot display a pending progress check") {
			t.Fatalf("older client's wait = %v, %s", oldWait.err, oldWait.output)
		}
		if replay := waitAny(owner); replay.err != nil || !strings.Contains(string(replay.output), "\"repeat\":true") ||
			!strings.Contains(string(replay.output), strings.SplitN(string(sent.output), "\n", 2)[0]) {
			t.Fatalf("wait after the old client = %v, %s", replay.err, replay.output)
		}
		if status := cliJSON[core.CoordinatorRequest](old, "status", receipt.RequestID, "--tool-groups"); status.ProgressCheck != nil ||
			status.AckID != "" || status.Reply != progressCheckQuestion || len(status.ToolGroups) != 1 || status.ToolGroups[0].Output != progressCheckOutput {
			t.Fatalf("status inspection through old client = %+v", status)
		}
	})
	t.Run("older service", func(t *testing.T) {
		h := progressCheckHarness(t)
		h.crash()
		previous := withBinary(h, previousBinary)
		previous.startService()
		owner := inClaudeConversation(h, deliveryOwnerSession)
		receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", progressCheckTask)
		pollUntil(t, func() bool {
			status := cliJSON[core.CoordinatorRequest](owner, "status", receipt.RequestID, "--tool-groups")
			return len(status.ToolGroups) == 1 && status.ToolGroups[0].Output == progressCheckOutput
		})
		if result := cliJSON[core.CoordinatorRequest](owner, "wait", receipt.RequestID, "--timeout", "2"); !result.WaitTimedOut ||
			result.ProgressCheck != nil || result.Stalled != nil || result.AckID != "" || result.Reply != progressCheckQuestion {
			t.Fatalf("wait against older service = %+v, want an inspectable timeout without an ack", result)
		}
	})
}
