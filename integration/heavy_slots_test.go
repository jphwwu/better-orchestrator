package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
)

// slotWaitEnv sets how long the heavy-command slot tests keep every slot
// held before they free one. The default keeps the suite fast; the
// measurement in docs/worktree-commands.md ran with 5m.
const slotWaitEnv = "BETTER_ORCHESTRATOR_TEST_SLOT_WAIT"

func slotWait(t *testing.T) time.Duration {
	t.Helper()
	value := os.Getenv(slotWaitEnv)
	if value == "" {
		return 3 * time.Second
	}
	wait, err := time.ParseDuration(value)
	if err != nil || wait <= 0 {
		t.Fatalf("%s=%q is not a duration", slotWaitEnv, value)
	}
	return wait
}

// longHarness lets the next harness live through the slot wait.
func longHarness(t *testing.T, wait time.Duration) {
	t.Helper()
	previous := harnessLifetime
	harnessLifetime = wait + 90*time.Second
	t.Cleanup(func() { harnessLifetime = previous })
}

// holdEverySlot sets the harness's heavy-command limit to 1 and takes that
// slot as another service of the same state root would.
func holdEverySlot(t *testing.T, h *harness) *heavyslots.Slot {
	t.Helper()
	settings, err := json.Marshal(map[string]any{"context_warning_threshold": 80, "heavy_command_limit": 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.stateDir, "settings.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := heavyslots.Open(filepath.Join(h.stateDir, "heavy-slots"), func() int { return 1 })
	if err != nil {
		t.Fatal(err)
	}
	slot, err := store.Acquire(h.context, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(slot.Release)
	return slot
}

// commitFakeXcodebuild commits a script named xcodebuild, so a worker's
// "sh ./xcodebuild test" is heavy and runs quickly in the host sandbox.
func commitFakeXcodebuild(h *harness) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.repo, "xcodebuild"), []byte("#!/bin/sh\necho \"fake xcodebuild $*\"\n"), 0700); err != nil {
		h.t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", "xcodebuild")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add a fake xcodebuild")
}

// waitInSlotQueue checks that the worker shows the wait in status, ps and
// its activity for the whole wait, then frees the held slot.
func waitInSlotQueue(t *testing.T, h *harness, requestID string, held *heavyslots.Slot, wait time.Duration) {
	t.Helper()
	pollUntilContext(t, h.context, func() bool {
		status := cliJSON[core.RequestStatus](h, "status", requestID)
		return status.HeavySlot != nil && status.HeavySlot.Waiting
	})
	started := time.Now()
	status := cliJSON[core.RequestStatus](h, "status", requestID)
	if *status.HeavySlot != (core.HeavySlotStatus{Waiting: true, Running: 1, Limit: 1, Position: 1}) {
		t.Fatalf("heavy_slot = %+v", status.HeavySlot)
	}
	if out, _, err := cliOutput(h, "ps"); err != nil || !strings.Contains(out, "slot wait (1 running)") {
		t.Errorf("ps does not show the wait: %v\n%s", err, out)
	}
	list := cliJSON[core.WorkerList](h, "list")
	if len(list.Workers) != 1 || list.Workers[0].HeavySlot == nil ||
		list.Workers[0].LatestActivity != "Waiting for a heavy-command slot (1 running)" {
		t.Errorf("list = %+v", list.Workers)
	}
	for time.Since(started) < wait {
		time.Sleep(min(10*time.Second, wait-time.Since(started)))
		status := cliJSON[core.RequestStatus](h, "status", requestID)
		if status.Status != "working" || status.HeavySlot == nil || !status.HeavySlot.Waiting {
			t.Fatalf("after %s of waiting: %s, heavy_slot %+v (%s)", time.Since(started).Round(time.Second), status.Status, status.HeavySlot, status.Error)
		}
	}
	held.Release()
	t.Logf("the command waited %s for its slot", time.Since(started).Round(time.Second))
}

// A check waits for the slot another service of the state root holds, and
// runs once it is free.
func TestCLICheckWaitsForASlotOfAnotherServiceOfTheStateRoot(t *testing.T) {
	var calls atomic.Int32
	h := newHarness(t, checkProvider(t, []checkStep{{"Implement the answer", "", "Nothing to change."}}, &calls))
	commitInitialFile(h)
	held := holdEverySlot(t, h)

	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Implement the answer",
		"--check", "grep -qx main shared.txt", "--no-review")
	waitInSlotQueue(t, h, writer.RequestID, held, slotWait(t))

	result := cliJSON[checkedRequest](h, "wait", writer.RequestID)
	if result.Status != "completed" || result.Check == nil || result.Check.Status != "passed" {
		t.Fatalf("request %s, check %+v", result.Status, result.Check)
	}
}

// A Claude Code host run of a heavy command waits for a slot while Claude
// Code holds the permission request, and its result still reaches the model.
func TestClaudeCodeHostRunWaitsForAHeavySlotAndDeliversItsResult(t *testing.T) {
	wait := slotWait(t)
	longHarness(t, wait)
	steps := []claudeStep{
		{id: "toolu_heavy", tool: "Bash", input: claudePacket{"command": "sh ./xcodebuild test", "description": "Test"},
			check: func(t *testing.T, text string, isError bool) {
				if isError || !strings.Contains(text, "fake xcodebuild test") {
					t.Errorf("the model got error=%v:\n%s", isError, text)
				}
			}},
	}
	reply, calls := scriptedClaude(t, steps, "Tested.")
	h := newClaudeCodeHarness(t, reply)
	commitInitialFile(h)
	commitFakeXcodebuild(h)
	held := holdEverySlot(t, h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--repo", h.repo, "--task", "Run the tests.")
	waitInSlotQueue(t, h, receipt.RequestID, held, wait)

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || status.Reply != "Tested." || status.HeavySlot != nil {
		t.Fatalf("request %s, reply %q, heavy_slot %+v (%s)", status.Status, status.Reply, status.HeavySlot, status.Error)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("the provider received %d requests, want 2", got)
	}
}

// A simulator test that Claude Code runs in its own sandbox after Allow once
// gets the allow only once the service holds a slot; Claude Code keeps the
// permission request open meanwhile, and the slot is free after the result.
func TestClaudeCodeAllowedHeavyCommandWaitsForASlotBeforeItRuns(t *testing.T) {
	wait := slotWait(t)
	longHarness(t, wait)
	command := "sh ./xcodebuild test -destination 'platform=iOS Simulator,name=iPhone 17'"
	steps := []claudeStep{
		{id: "toolu_simulator", tool: "Bash", input: claudePacket{"command": command, "description": "Test"},
			check: func(t *testing.T, text string, isError bool) {
				if isError || !strings.Contains(text, "fake xcodebuild test") {
					t.Errorf("the model got error=%v:\n%s", isError, text)
				}
			}},
	}
	reply, _ := scriptedClaude(t, steps, "Tested.")
	h := newClaudeCodeHarness(t, reply)
	commitInitialFile(h)
	commitFakeXcodebuild(h)
	held := holdEverySlot(t, h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals", "--repo", h.repo, "--task", "Run the simulator tests.")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	if approval.Command != command {
		t.Fatalf("approval = %+v", approval)
	}
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
		t.Fatalf("allow: HTTP %d", code)
	}
	waitInSlotQueue(t, h, receipt.RequestID, held, wait)

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || status.Reply != "Tested." || status.HeavySlot != nil {
		t.Fatalf("request %s, reply %q, heavy_slot %+v (%s)", status.Status, status.Reply, status.HeavySlot, status.Error)
	}
	store, err := heavyslots.Open(filepath.Join(h.stateDir, "heavy-slots"), func() int { return 1 })
	if err != nil {
		t.Fatal(err)
	}
	if usage := store.Usage(); usage.Running != 0 {
		t.Fatalf("running after the request = %d", usage.Running)
	}
}

// An OpenCode better_orchestrator_shell call of a heavy command waits for a
// slot while OpenCode waits for the MCP call, and its result is the call's.
func TestInstalledOpenCodeShellToolWaitsForAHeavySlotAndDeliversItsResult(t *testing.T) {
	wait := slotWait(t)
	longHarness(t, wait)
	var mu sync.Mutex
	var final openCodeModelRequest
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool(shellToolName) {
			return map[string]any{"content": "fixture"}
		}
		mu.Lock()
		defer mu.Unlock()
		if !request.hasResult("heavy") {
			return shellToolCall("heavy", "sh ./xcodebuild test")
		}
		final = request
		return map[string]any{"content": "Tested."}
	})
	setWorkerIdentity(t)
	h := newSessionFixture(t)
	commitInitialFile(h)
	commitFakeXcodebuild(h)
	held := holdEverySlot(t, h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--task", "Run the tests.")
	waitInSlotQueue(t, h, receipt.RequestID, held, wait)

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || status.Reply != "Tested." {
		t.Fatalf("request %s, reply %q (%s)", status.Status, status.Reply, status.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if !final.resultContains("heavy", "fake xcodebuild test") || final.resultContains("heavy", "stopped the command") {
		t.Errorf("the call's result lacks the command's output: %+v", final.Messages)
	}
}
