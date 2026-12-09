package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// openCodeStep is one tool call of a scripted OpenCode model.
type openCodeStep struct {
	id, tool string
	args     map[string]any
}

// openCodeScript plays steps, one per model request, and ends the turn with
// reply. A step counts as done once the provider received a result for it,
// also a declined one: Better Orchestrator declines the calls it ran itself
// and reports them in a follow-up prompt. reports returns the text of every
// follow-up prompt the provider received, and requests their number.
type openCodeScript struct {
	mu       sync.Mutex
	reports  map[string]bool
	requests int
}

func scriptedOpenCode(t *testing.T, steps []openCodeStep, reply string) *openCodeScript {
	t.Helper()
	script := &openCodeScript{reports: map[string]bool{}}
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("shell") {
			return map[string]any{"content": "fixture"}
		}
		script.mu.Lock()
		script.requests++
		for _, text := range request.userTexts() {
			if strings.Contains(text, "Better Orchestrator tool output") {
				script.reports[text] = true
			}
		}
		script.mu.Unlock()

		for _, step := range steps {
			if !request.hasResult(step.id) {
				return openCodeTool(step.id, step.tool, step.args)
			}
		}
		return map[string]any{"content": reply}
	})
	return script
}

// report returns the follow-up prompt that reports an operation, or "".
func (s *openCodeScript) report(operation string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for text := range s.reports {
		if strings.Contains(text, fmt.Sprintf("Command: %q", operation)) ||
			strings.Contains(text, fmt.Sprintf("Operation: %q", operation)) {
			return text
		}
	}
	return ""
}

func TestOpenCodeReportsDeclinedStepsAndCompletesByDefault(t *testing.T) {
	port, accepted := countingListener(t)
	network := fmt.Sprintf("curl -sS http://127.0.0.1:%d/", port)
	const simulator = "xcrun simctl list"
	const background = "sleep 1"
	const fetch = "https://docs.example.invalid"
	const reply = "The network check, simulator, background command and web fetch were blocked."
	steps := []openCodeStep{
		writeFileStep("write-check", "net_check.sh", netCheckScript(port)),
		shellStep("host-denial", "sh net_check.sh"),
		shellStep("network", network),
		shellStep("simulator", simulator),
		{id: "background", tool: "shell", args: map[string]any{"command": background, "description": "Wait", "background": true}},
		{id: "fetch", tool: "webfetch", args: map[string]any{"url": fetch, "format": "markdown"}},
	}
	script := scriptedOpenCode(t, steps, reply)
	h := newSessionFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--task", "Check the environment.")
	status := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if status.Status != "completed" || status.Reply != reply || len(status.Approvals) != 0 {
		t.Fatalf("want a completed request without approvals, got %+v", status)
	}
	for _, step := range []string{network, simulator, background, fetch} {
		if report := script.report(step); !strings.Contains(report, "approvals are disabled") {
			t.Errorf("the provider received no denial reason for %q: %q", step, report)
		}
	}
	if report := script.report("sh net_check.sh"); !strings.Contains(report, "exit code 1 (failure)") ||
		!strings.Contains(report, "Seatbelt denied") {
		t.Errorf("the provider did not receive the original host sandbox result: %q", report)
	}
	if got := accepted.Load(); got != 0 {
		t.Errorf("the host sandbox test reached the listener %d times", got)
	}
	expectRuns(t, waitForWritingCheckout(h, receipt.WorkerID).Path, "host")
}

// userTexts returns the text of every user message, whether OpenCode sent
// it as a string or as content parts.
func (r openCodeModelRequest) userTexts() []string {
	var texts []string
	for _, message := range r.Messages {
		if message.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(message.Content, &text) != nil {
			var parts []struct{ Text string }
			_ = json.Unmarshal(message.Content, &parts)
			for _, part := range parts {
				text += part.Text
			}
		}
		texts = append(texts, text)
	}
	return texts
}

func writeFileStep(id, path, content string) openCodeStep {
	return openCodeStep{id: id, tool: "write", args: map[string]any{"path": path, "content": content}}
}

func shellStep(id, command string) openCodeStep {
	return openCodeStep{id: id, tool: "shell", args: map[string]any{"command": command, "description": "Step " + id}}
}

// netCheckScript is a test the worker writes: it records each run with its
// TMPDIR, which tells the host sandbox from the runtime's own, and opens a
// connection to a host that is not the provider.
func netCheckScript(port int) string {
	return fmt.Sprintf("echo \"run $TMPDIR\" >> runs.log\n/usr/bin/nc -w 3 127.0.0.1 %d </dev/null && echo connected\n", port)
}

// A writing OpenCode worker's test that connects to a host other than the
// provider runs once in the host sandbox without an approval and fails; the
// fallback approval shows the denied port, and Deny gives the model that
// first result in a follow-up prompt. Every result carries the command's
// real exit code, and the provider stays reachable throughout.
func TestOpenCodeRunsAWorkersTestInTheHostSandboxWithoutAsking(t *testing.T) {
	port, accepted := countingListener(t)
	steps := []openCodeStep{
		writeFileStep("write-check", "net_check.sh", netCheckScript(port)),
		writeFileStep("write-ok", "ok.sh", "echo \"run $TMPDIR\" >> runs.log\necho built\necho careful >&2\n"),
		writeFileStep("write-fail", "fail.sh", "echo failing >&2\nexit 4\n"),
		shellStep("check", "sh net_check.sh"),
		shellStep("ok", "sh ok.sh"),
		shellStep("fail", "sh fail.sh"),
	}
	script := scriptedOpenCode(t, steps, "Checked.")
	h := newSessionFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "Check the build.")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	if approval.Kind != runtime.HostSandboxDenialKind || approval.Command != "sh net_check.sh" ||
		!strings.Contains(strings.Join(approval.Denials, "\n"), fmt.Sprintf(":%d", port)) ||
		!strings.Contains(approval.Rights, "OpenCode's own sandbox") {
		t.Fatalf("fallback approval = %+v", approval)
	}
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "deny"); code != http.StatusOK {
		t.Fatalf("deny the run in OpenCode's sandbox: HTTP %d", code)
	}

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || status.Reply != "Checked." || len(status.Approvals) != 1 {
		t.Fatalf("want one fallback approval and a completed turn, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
	for command, wants := range map[string][]string{
		"sh net_check.sh": {"exit code 1 (failure)", "Seatbelt denied", fmt.Sprint(port)},
		"sh ok.sh":        {"exit code 0 (success)", "> built\n> [stderr]\n> careful"},
		"sh fail.sh":      {"exit code 4 (failure)", "> [stderr]\n> failing"},
	} {
		report := script.report(command)
		for _, want := range wants {
			if !strings.Contains(report, want) {
				t.Errorf("the follow-up report of %q lacks %q:\n%s", command, want, report)
			}
		}
		if strings.Contains(report, "\nconnected") {
			t.Errorf("the worker's test connected in the host sandbox:\n%s", report)
		}
	}
	script.mu.Lock()
	requests := script.requests
	script.mu.Unlock()
	if requests != len(steps)+1 {
		t.Errorf("the provider received %d requests, want %d", requests, len(steps)+1)
	}
	if got := accepted.Load(); got != 0 {
		t.Errorf("the worker's test reached the other host %d times", got)
	}
	expectRuns(t, waitForWritingCheckout(h, receipt.WorkerID).Path, "host", "host")
}

// Allow once on the fallback approval lets OpenCode run the command again
// in its own sandbox, which has the network; the model gets that result.
// Allow once does not stick: the same command repeated runs in the host
// sandbox again and asks again.
func TestOpenCodeRunsADeniedCommandAgainInItsSandboxAfterAllowOnce(t *testing.T) {
	port, accepted := countingListener(t)
	steps := []openCodeStep{
		writeFileStep("write-check", "net_check.sh", netCheckScript(port)),
		shellStep("check", "sh net_check.sh"),
		shellStep("check-again", "sh net_check.sh"),
	}
	var connected bool
	var mu sync.Mutex
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("shell") {
			return map[string]any{"content": "fixture"}
		}
		for _, step := range steps {
			if !request.hasResult(step.id) {
				return openCodeTool(step.id, step.tool, step.args)
			}
		}
		mu.Lock()
		connected = request.resultContains("check", "connected")
		mu.Unlock()
		return map[string]any{"content": "Checked again."}
	})
	h := newSessionFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "Check the network.")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	if approval.Kind != runtime.HostSandboxDenialKind {
		t.Fatalf("approval = %+v", approval)
	}
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
		t.Fatalf("allow the run in OpenCode's sandbox: HTTP %d", code)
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
	mu.Lock()
	defer mu.Unlock()
	if !connected {
		t.Error("the model did not get the second run's result")
	}
	expectRuns(t, waitForWritingCheckout(h, receipt.WorkerID).Path, "host", "runtime", "host")
}

// Commands that visibly need the network and background commands ask as
// before; nothing of them runs in the host sandbox.
func TestOpenCodeAsksForNetworkAndBackgroundCommands(t *testing.T) {
	commands := []string{"curl -sS http://127.0.0.1:9/", "sh -c 'sleep 1'"}
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("shell") {
			return map[string]any{"content": "fixture"}
		}
		// The latest step's task is the last user message that names one.
		for index := len(commands) - 1; index >= 0; index-- {
			command := commands[index]
			id := fmt.Sprintf("step-%d", index)
			if request.hasUserText("Run step " + fmt.Sprint(index) + ".") {
				if request.hasResult(id) {
					return map[string]any{"content": "Step done."}
				}
				return openCodeTool(id, "shell", map[string]any{"command": command, "description": "Step", "background": index == 1})
			}
		}
		return map[string]any{"content": "Unknown step."}
	})
	h := newSessionFixture(t)
	commitInitialFile(h)

	workerID := ""
	for index, command := range commands {
		task := "Run step " + fmt.Sprint(index) + "."
		var receipt testReceipt
		if workerID == "" {
			receipt = cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", task)
			workerID = receipt.WorkerID
		} else {
			receipt = cliJSON[testReceipt](h, "submit", "--worker", workerID, "--task", task)
		}
		approval := waitForPendingApproval(h, receipt.RequestID, 1)
		if approval.Kind != "command" || approval.Command != command {
			t.Fatalf("approval %d = %+v, want %q", index, approval, command)
		}
		if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "deny"); code != http.StatusOK {
			t.Fatalf("deny %q: HTTP %d", command, code)
		}
		if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); len(status.Approvals) != 1 {
			t.Fatalf("step %d: want one approval, got %+v", index, status.Approvals)
		}
	}
}

// Canceling the request while a command runs in the host sandbox ends the
// command; the model receives no result and makes no further request.
func TestOpenCodeCancelEndsACommandInTheHostSandbox(t *testing.T) {
	script := scriptedOpenCode(t, []openCodeStep{
		shellStep("slow", "sh -c 'touch started; sleep 5; touch finished'"),
	}, "Never.")
	h := newSessionFixture(t)
	// Only the owning conversation may cancel the worker.
	h = inClaudeConversation(h, deliveryOwnerSession)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--task", "Wait.")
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
	script.mu.Lock()
	defer script.mu.Unlock()
	if script.requests != 1 {
		t.Errorf("the provider received %d requests, want only the first", script.requests)
	}
}
