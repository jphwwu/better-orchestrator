package integration

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// claudeStep is one tool call of a scripted Claude Code model. check, if
// set, inspects the tool result the provider received for it.
type claudeStep struct {
	id, tool string
	input    claudePacket
	check    func(t *testing.T, text string, isError bool)
}

// scriptedClaude returns a provider handler that plays steps, one per model
// request, checks each step's result in the following request and ends the
// turn with reply. It also returns the number of provider requests.
func scriptedClaude(t *testing.T, steps []claudeStep, reply string) (func(http.ResponseWriter, *http.Request, claudeModelRequest), *atomic.Int32) {
	var calls atomic.Int32
	return func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		call := calls.Add(1)
		index := int(call) - 1
		if index > 0 && index <= len(steps) {
			previous := steps[index-1]
			text, isError, found := claudeToolResult(request, previous.id)
			switch {
			case !found:
				t.Errorf("the provider received no tool result for %s", previous.id)
			case previous.check != nil:
				previous.check(t, text, isError)
			}
		}
		if index < len(steps) {
			step := steps[index]
			claudeSSE(w, request.Model, call, "tool_use", claudePacket{"type": "tool_use", "id": step.id, "name": step.tool, "input": step.input})
			return
		}
		claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": reply})
	}, &calls
}

// countingListener is a test-owned TCP service that is not the provider.
func countingListener(t *testing.T) (int, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var accepted atomic.Int32
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			connection.Close()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, &accepted
}

// netCheck is a test the worker writes: it records each run with its
// TMPDIR, which tells the host sandbox from Claude Code's own, and opens a
// connection to a host that is not the provider.
func netCheck(port int) claudePacket {
	return claudePacket{"file_path": "net_check.sh", "content": fmt.Sprintf(
		"echo \"run $TMPDIR\" >> runs.log\n/usr/bin/nc -w 3 127.0.0.1 %d </dev/null && echo connected\n", port)}
}

func expectRuns(t *testing.T, checkout string, where ...string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(checkout, "runs.log"))
	if err != nil {
		t.Fatalf("read the runs of the worker's test: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != len(where) {
		t.Fatalf("the worker's test ran %d times, want %d:\n%s", len(lines), len(where), data)
	}
	for index, line := range lines {
		// The host sandbox's TMPDIR is better-orchestrator-<runtime>-host-*.
		inHost := strings.Contains(line, "-host-")
		if inHost != (where[index] == "host") {
			t.Errorf("run %d was %q, want it in the %s sandbox", index+1, line, where[index])
		}
	}
}

func TestClaudeCodeReportsDeclinedStepsAndCompletesByDefault(t *testing.T) {
	port, accepted := countingListener(t)
	network := fmt.Sprintf("curl -sS http://127.0.0.1:%d/", port)
	const finalReply = "The network check, simulator and background command were blocked."
	checkDenial := func(t *testing.T, text string, isError bool) {
		if !isError || !strings.Contains(text, "approvals are disabled") {
			t.Errorf("the provider received error=%v with %q", isError, text)
		}
	}
	steps := []claudeStep{
		{id: "toolu_write_check", tool: "Write", input: netCheck(port)},
		{id: "toolu_check", tool: "Bash", input: claudePacket{"command": "sh net_check.sh"},
			check: func(t *testing.T, text string, isError bool) {
				if !isError || !strings.Contains(text, "Exit code 1") || !strings.Contains(text, "Seatbelt denied") {
					t.Errorf("the original host result reached the provider with error=%v and %q", isError, text)
				}
			}},
		{id: "toolu_network", tool: "Bash", input: claudePacket{"command": network}, check: checkDenial},
		{id: "toolu_simulator", tool: "Bash", input: claudePacket{"command": "xcrun simctl list"}, check: checkDenial},
		// Claude Code runs commands it considers read-only, such as sleep,
		// without asking; the worker's own script is not one of them. Had
		// it run, runs.log would show a second run.
		{id: "toolu_background", tool: "Bash", input: claudePacket{"command": "sh net_check.sh", "run_in_background": true}, check: checkDenial},
	}
	reply, calls := scriptedClaude(t, steps, finalReply)
	h := newClaudeCodeHarness(t, reply)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--repo", h.repo, "--task", "Check the environment.")
	status := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if status.Status != "completed" || status.Reply != finalReply || len(status.Approvals) != 0 {
		t.Fatalf("want a completed request without approvals, got %+v", status)
	}
	if got := calls.Load(); got != int32(len(steps)+1) {
		t.Errorf("the provider received %d requests, want %d", got, len(steps)+1)
	}
	if got := accepted.Load(); got != 0 {
		t.Errorf("the host sandbox test reached the listener %d times", got)
	}
	expectRuns(t, waitForWritingCheckout(h, receipt.WorkerID).Path, "host")
}

// A writing Claude Code worker's test that connects to a host other than
// the provider runs once in the host sandbox without an approval and
// fails; the fallback approval shows the denied port, Deny gives the model
// that first result. Exit statuses reach the model as Claude Code reports
// its own commands, and the provider stays reachable throughout.
func TestClaudeCodeRunsAWorkersTestInTheHostSandboxWithoutAsking(t *testing.T) {
	port, accepted := countingListener(t)
	steps := []claudeStep{
		{id: "toolu_write_check", tool: "Write", input: netCheck(port)},
		{id: "toolu_write_ok", tool: "Write", input: claudePacket{"file_path": "ok.sh",
			"content": "echo \"run $TMPDIR\" >> runs.log\necho built\necho careful >&2\n"}},
		{id: "toolu_write_fail", tool: "Write", input: claudePacket{"file_path": "fail.sh", "content": "echo failing >&2\nexit 4\n"}},
		{id: "toolu_check", tool: "Bash", input: claudePacket{"command": "sh net_check.sh", "description": "Run the network check"},
			check: func(t *testing.T, text string, isError bool) {
				if !isError || !strings.Contains(text, "Exit code 1") || !strings.Contains(text, "Seatbelt denied") ||
					!strings.Contains(text, fmt.Sprint(port)) || strings.Contains(text, "connected") {
					t.Errorf("after Deny the model got error=%v:\n%s", isError, text)
				}
			}},
		{id: "toolu_ok", tool: "Bash", input: claudePacket{"command": "sh ok.sh", "description": "Build"},
			check: func(t *testing.T, text string, isError bool) {
				if isError || !strings.Contains(text, "built\n[stderr]\ncareful") || !strings.Contains(text, "exit code 0") {
					t.Errorf("a successful command reached the model with error=%v:\n%s", isError, text)
				}
			}},
		{id: "toolu_fail", tool: "Bash", input: claudePacket{"command": "sh fail.sh", "description": "Fail"},
			check: func(t *testing.T, text string, isError bool) {
				if !isError || !strings.Contains(text, "Exit code 4") || !strings.Contains(text, "[stderr]\nfailing") {
					t.Errorf("a failing command reached the model with error=%v:\n%s", isError, text)
				}
			}},
	}
	reply, calls := scriptedClaude(t, steps, "Checked.")
	h := newClaudeCodeHarness(t, reply)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals", "--repo", h.repo, "--task", "Check the build.")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	if approval.Kind != runtime.HostSandboxDenialKind || approval.Command != "sh net_check.sh" ||
		!strings.Contains(strings.Join(approval.Denials, "\n"), fmt.Sprintf(":%d", port)) {
		t.Fatalf("fallback approval = %+v", approval)
	}
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "deny"); code != http.StatusOK {
		t.Fatalf("deny the run in Claude Code's sandbox: HTTP %d", code)
	}

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || status.Reply != "Checked." || len(status.Approvals) != 1 {
		t.Fatalf("want one fallback approval and a completed turn, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
	if got := calls.Load(); got != int32(len(steps)+1) {
		t.Errorf("the provider received %d requests, want %d", got, len(steps)+1)
	}
	if got := accepted.Load(); got != 0 {
		t.Errorf("the worker's test reached the other host %d times", got)
	}
	expectRuns(t, waitForWritingCheckout(h, receipt.WorkerID).Path, "host", "host")
}

// Allow once on the fallback approval runs the command again in Claude
// Code's own sandbox, which has the network; the model gets that result.
// Allow once does not stick: the same command repeated runs in the host
// sandbox again and asks again.
func TestClaudeCodeRunsADeniedCommandAgainInItsSandboxAfterAllowOnce(t *testing.T) {
	port, accepted := countingListener(t)
	steps := []claudeStep{
		{id: "toolu_write_check", tool: "Write", input: netCheck(port)},
		{id: "toolu_check", tool: "Bash", input: claudePacket{"command": "sh net_check.sh", "description": "Run the network check"},
			check: func(t *testing.T, text string, isError bool) {
				if isError || !strings.Contains(text, "connected") {
					t.Errorf("the model did not get the second run's result: error=%v\n%s", isError, text)
				}
			}},
		{id: "toolu_check_again", tool: "Bash", input: claudePacket{"command": "sh net_check.sh", "description": "Run the network check"}},
	}
	reply, _ := scriptedClaude(t, steps, "Checked again.")
	h := newClaudeCodeHarness(t, reply)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals", "--repo", h.repo, "--task", "Check the network.")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	if approval.Kind != runtime.HostSandboxDenialKind {
		t.Fatalf("approval = %+v", approval)
	}
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
		t.Fatalf("allow the run in Claude Code's sandbox: HTTP %d", code)
	}
	again := waitForPendingApproval(h, receipt.RequestID, 2)
	if again.Kind != runtime.HostSandboxDenialKind {
		t.Fatalf("the repeated command: approval = %+v", again)
	}
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), again.ID, "deny"); code != http.StatusOK {
		t.Fatalf("deny the repeated run: HTTP %d", code)
	}

	if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "completed" {
		t.Fatalf("request %s (%s)", status.Status, status.Error)
	}
	if got := accepted.Load(); got != 1 {
		t.Errorf("the other host saw %d connections, want 1 from the second run", got)
	}
	expectRuns(t, waitForWritingCheckout(h, receipt.WorkerID).Path, "host", "runtime", "host")
}

// A command longer than Claude Code's Bash timeout is not cut off: Claude
// Code waits for the permission answer and only runs the short display
// command. Commands that visibly need the network and background commands
// ask as before.
func TestClaudeCodeKeepsLongCommandsAndAsksForNetworkAndBackgroundCommands(t *testing.T) {
	steps := []claudeStep{
		{id: "toolu_long", tool: "Bash", input: claudePacket{"command": "sh -c 'sleep 4; echo slept'", "description": "Wait"},
			check: func(t *testing.T, text string, isError bool) {
				if isError || !strings.Contains(text, "slept") {
					t.Errorf("the long command reached the model with error=%v:\n%s", isError, text)
				}
			}},
		{id: "toolu_curl", tool: "Bash", input: claudePacket{"command": "curl -sS http://127.0.0.1:9/", "description": "Fetch"}},
		{id: "toolu_background", tool: "Bash", input: claudePacket{"command": "sh -c 'sleep 1'", "description": "Wait",
			"run_in_background": true}},
	}
	reply, _ := scriptedClaude(t, steps, "Done.")
	h := newClaudeCodeHarnessWithSettings(t, reply, func(config, _ string) {
		binary := os.Getenv("BETTER_ORCHESTRATOR_CLAUDE")
		path := filepath.Join(config, "claude-short-timeout")
		script := "#!/bin/sh\nexport BASH_DEFAULT_TIMEOUT_MS=2000 BASH_MAX_TIMEOUT_MS=2000\nexec " + shellPath(binary) + " \"$@\"\n"
		if err := os.WriteFile(path, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", path)
	})
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals", "--repo", h.repo, "--task", "Wait and fetch.")
	for index, want := range []string{"curl -sS http://127.0.0.1:9/", "sh -c 'sleep 1'"} {
		approval := waitForPendingApproval(h, receipt.RequestID, index+1)
		if approval.Kind != "command" || approval.Command != want {
			t.Fatalf("approval %d = %+v, want %q", index+1, approval, want)
		}
		if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "deny"); code != http.StatusOK {
			t.Fatalf("deny %q: HTTP %d", want, code)
		}
	}
	if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "completed" || len(status.Approvals) != 2 {
		t.Fatalf("request %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
}

// Canceling the request while a command runs in the host sandbox ends the
// command; the model receives no result and makes no further request.
func TestClaudeCodeCancelEndsACommandInTheHostSandbox(t *testing.T) {
	steps := []claudeStep{
		{id: "toolu_slow", tool: "Bash", input: claudePacket{"command": "sh -c 'touch started; sleep 5; touch finished'", "description": "Wait"}},
	}
	reply, calls := scriptedClaude(t, steps, "Never.")
	h := newClaudeCodeHarness(t, reply)
	// Only the owning conversation may cancel the worker.
	h = inClaudeConversation(h, deliveryOwnerSession)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--repo", h.repo, "--task", "Wait.")
	checkout := waitForWritingCheckout(h, receipt.WorkerID).Path
	pollUntilContext(t, h.context, func() bool {
		_, err := os.Stat(filepath.Join(checkout, "started"))
		return err == nil
	})
	cliJSON[cancelReceipt](h, "cancel", receipt.WorkerID)
	if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "canceled" {
		t.Fatalf("request %s (%s)", status.Status, status.Error)
	}

	time.Sleep(6 * time.Second)
	if _, err := os.Stat(filepath.Join(checkout, "finished")); err == nil {
		t.Error("the canceled command kept running")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("the provider received %d requests, want only the first", got)
	}
}
