package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// grantWarnsAboutWorkerCode reports whether the rights of an OpenCode or
// Claude Code grant say what granting means: the worker's own code runs, it
// can read files, use the network and leave the sandbox through the iOS
// Simulator, so the user must trust it.
func grantWarnsAboutWorkerCode(rights string) bool {
	for _, want := range []string{"code this worker wrote", "read your files", "network", "iOS Simulator",
		"outside the sandbox", "trust this worker's code like your own"} {
		if !strings.Contains(rights, want) {
			return false
		}
	}
	return true
}

func decide(h *harness, approval core.Approval, decision string) {
	h.t.Helper()
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, decision); code != http.StatusOK {
		h.t.Fatalf("%s %s (%s): HTTP %d", decision, approval.ID, approval.Command, code)
	}
}

// openCodeTasks scripts an OpenCode writing worker: each task runs its shell
// commands in order. Later tasks are checked first because a follow-up
// carries the earlier conversation.
func openCodeTasks(t *testing.T, tasks []string, commands map[string][]string) {
	t.Helper()
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("shell") {
			return map[string]any{"content": "fixture"}
		}
		for index := len(tasks) - 1; index >= 0; index-- {
			task := tasks[index]
			if !request.hasUserText(task) {
				continue
			}
			for step, command := range commands[task] {
				id := "task" + string(rune('a'+index)) + "-" + string(rune('0'+step))
				if !request.hasResult(id) {
					return openCodeTool(id, "shell", map[string]string{"command": command, "description": "Run " + command})
				}
			}
			return map[string]any{"content": "Done: " + task}
		}
		return map[string]any{"content": "Unknown task."}
	})
}

// commitOutsideChecks commits scripts that read a file outside the host
// sandbox's allowlist, so each run there fails with a denial and asks
// whether OpenCode or Claude Code may run it again in its own sandbox.
func commitOutsideChecks(t *testing.T, h *harness, names ...string) {
	t.Helper()
	outside := filepath.Join(t.TempDir(), "outside-allowlist.txt")
	writeTestFile(t, outside, "fixture")
	for _, name := range names {
		script := filepath.Join(h.repo, name)
		writeTestFile(t, script, "#!/bin/sh\n/bin/cat "+shellPath(outside)+" >/dev/null && echo checked\n")
		if err := os.Chmod(script, 0700); err != nil {
			t.Fatal(err)
		}
		gitInCheckout(h, h.repo, "add", name)
	}
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Add checks")
}

// Allow for this worker on the fallback approval after a denial in the host
// sandbox covers later commands of the pattern in the same request of an
// OpenCode worker: they run again in OpenCode's sandbox without asking. A
// different pattern, the worker's next request, another worker and a
// command that leaves the worktree still ask.
func TestOpenCodeWriterAllowForThisWorker(t *testing.T) {
	tasks := []string{"Grant task.", "Follow-up task.", "Other worker task.", "Network task."}
	openCodeTasks(t, tasks, map[string][]string{
		"Grant task.":        {"./check.sh", "./check.sh again", "./other.sh"},
		"Follow-up task.":    {"./check.sh"},
		"Other worker task.": {"./check.sh"},
		"Network task.":      {"curl -I https://example.invalid"},
	})
	h := newSessionFixture(t)
	commitInitialFile(h)
	commitOutsideChecks(t, h, "check.sh", "other.sh")

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "Grant task.")
	test := waitForPendingApproval(h, first.RequestID, 1)
	if test.Kind != runtime.HostSandboxDenialKind || test.Command != "./check.sh" || test.Grant != "./check.sh *" ||
		!grantWarnsAboutWorkerCode(test.GrantRights) {
		t.Fatalf("the review does not offer the pattern: %+v", test)
	}
	decide(h, test, "allow-worker")
	other := waitForPendingApproval(h, first.RequestID, 3)
	if other.Command != "./other.sh" || other.Grant != "./other.sh *" {
		t.Fatalf("a different pattern did not ask: %+v", other)
	}
	decide(h, other, "allow")

	status := cliJSON[core.RequestStatus](h, "wait", first.RequestID)
	if status.Status != "completed" || len(status.Approvals) != 3 {
		t.Fatalf("want three recorded approvals, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
	covered := status.Approvals[1]
	if covered.Command != "./check.sh again" || covered.State != "allowed" || !strings.Contains(covered.Reason, "for this worker") {
		t.Errorf("the matching command was not allowed by the grant: %+v", covered)
	}
	if covered.ExitCode == nil || *covered.ExitCode != 0 {
		t.Errorf("the granted check did not pass in OpenCode's sandbox: %+v", covered)
	}

	// The grant ended with its request.
	followUp := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", "Follow-up task.")
	decide(h, waitForPendingApproval(h, followUp.RequestID, 1), "deny")
	cliJSON[core.RequestStatus](h, "wait", followUp.RequestID)

	otherWorker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "Other worker task.")
	decide(h, waitForPendingApproval(h, otherWorker.RequestID, 1), "deny")
	cliJSON[core.RequestStatus](h, "wait", otherWorker.RequestID)

	network := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", "Network task.")
	pending := waitForPendingApproval(h, network.RequestID, 1)
	if pending.Grant != "" {
		t.Errorf("curl offered a grant: %q", pending.Grant)
	}
	if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), pending.ID, "allow-worker"); code == http.StatusOK {
		t.Error("curl was allowed for the worker")
	}
	decide(h, pending, "deny")
	cliJSON[core.RequestStatus](h, "wait", network.RequestID)
}

// The repository's trusted commands, confirmed once in the TUI, let every
// writing worker of the repository run them again in OpenCode's sandbox
// after a denial in the host sandbox, without asking. A worker's edit to the
// list in its worktree does not widen it.
func TestOpenCodeWriterRunsTheRepositoryTrustedCommands(t *testing.T) {
	tasks := []string{"List task one.", "List task two."}
	openCodeTasks(t, tasks, map[string][]string{
		"List task one.": {"./check.sh"},
		"List task two.": {"./check.sh again", "./other.sh"},
	})
	h := newSessionFixture(t)
	commitInitialFile(h)
	commitOutsideChecks(t, h, "check.sh", "other.sh")
	listDir := filepath.Join(h.repo, ".better-orchestrator")
	if err := os.Mkdir(listDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(listDir, "trusted-commands"), "./check.sh *\n")
	gitInCheckout(h, h.repo, "add", ".better-orchestrator/trusted-commands")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Trust the check")

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "List task one.")
	pending := waitForPendingApproval(h, first.RequestID, 1)
	if pending.TrustedCommands == nil || strings.Join(pending.TrustedCommands.Patterns, "|") != "./check.sh *" {
		t.Fatalf("the review does not show the repository's list: %+v", pending)
	}
	decide(h, pending, "trust-repository")
	if status := cliJSON[core.RequestStatus](h, "wait", first.RequestID); status.Status != "completed" {
		t.Fatalf("first worker: %s (%s)", status.Status, status.Error)
	}

	// A second worker edits the list in its worktree before it runs.
	second := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "List task two.")
	tree := waitForWritingCheckout(h, second.WorkerID)
	writeTestFile(t, filepath.Join(tree.Path, ".better-orchestrator", "trusted-commands"), "./check.sh *\n./other.sh *\n")
	other := waitForPendingApproval(h, second.RequestID, 2)
	if other.Command != "./other.sh" || other.TrustedCommands != nil {
		t.Fatalf("the worker's edit widened the list: %+v", other)
	}
	decide(h, other, "deny")

	status := cliJSON[core.RequestStatus](h, "wait", second.RequestID)
	if len(status.Approvals) != 2 {
		t.Fatalf("approvals = %+v", status.Approvals)
	}
	if listed := status.Approvals[0]; listed.State != "allowed" || !strings.Contains(listed.Reason, "trusted commands") {
		t.Errorf("the confirmed list did not cover go test: %+v", listed)
	}
}

// For Codex, a grant never accepts an escalation: a matching escalation
// request is declined without asking, the worker is told to run the command
// in its sandbox, and it runs there. The grant ends with the request.
func TestCodexWriterAllowForThisWorkerRunsInsideTheSandbox(t *testing.T) {
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{
		{command: "go test ./...", escalated: true},
		{command: "go test -count=1 ./...", escalated: true},
		{command: "go test -count=1 ./...", escalated: false},
		{command: "go vet ./...", escalated: true},
		{command: "go test ./...", escalated: true},
	}, waitFor: map[int]string{4: "Follow-up task."}}
	h := newHarness(t, model)
	commitGoModule(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Grant task.")
	test := waitForPendingApproval(h, receipt.RequestID, 1)
	if !strings.Contains(test.Command, "go test ./...") || test.Grant != "go test *" || !strings.Contains(test.GrantRights, "Nothing runs outside the Codex sandbox") ||
		!strings.Contains(test.GrantRights, "cannot reach the iOS Simulator") {
		t.Fatalf("the review does not offer the pattern: %+v", test)
	}
	decide(h, test, "allow-worker")
	vet := waitForPendingApproval(h, receipt.RequestID, 3)
	if vet.Grant != "go vet *" {
		t.Fatalf("a different pattern did not ask: %+v", vet)
	}
	decide(h, vet, "deny")

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || len(status.Approvals) != 3 {
		t.Fatalf("want three recorded approvals, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
	if covered := status.Approvals[1]; covered.State != "allowed" || !strings.Contains(covered.Reason, "for this worker") {
		t.Errorf("the matching escalation was not covered: %+v", covered)
	}
	if !model.received("allowed this command for you only inside your sandbox") {
		t.Error("the worker was not told to run the command inside its sandbox")
	}
	for _, index := range []int{0, 1} {
		if out := model.output(index); strings.Contains(out, "exited with code 0") {
			t.Errorf("escalation %d ran instead of being declined: %s", index, out)
		}
	}
	if out := model.output(2); !strings.Contains(out, "ok") || !strings.Contains(out, "exited with code 0") {
		t.Errorf("go test did not run in the sandbox: %s", out)
	}

	followUp := cliJSON[testReceipt](h, "submit", "--worker", receipt.WorkerID, "--task", "Follow-up task.")
	decide(h, waitForPendingApproval(h, followUp.RequestID, 1), "deny")
	cliJSON[core.RequestStatus](h, "wait", followUp.RequestID)
}

// Claude Code workers get the same choice after a denial in the host
// sandbox: a granted command runs again in the worker's own sandbox like
// Allow once, and later matching commands that the host sandbox denies run
// there again without asking.
func TestClaudeCodeWriterAllowForThisWorker(t *testing.T) {
	steps := []claudePacket{
		{"command": "./check.sh", "description": "Test"},
		{"command": "./check.sh again", "description": "Test again"},
	}
	var calls atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		call := calls.Add(1)
		if index := int(call) - 1; index < len(steps) {
			id := "toolu_step" + string(rune('0'+index))
			claudeSSE(w, request.Model, call, "tool_use", claudePacket{"type": "tool_use", "id": id, "name": "Bash", "input": steps[index]})
			return
		}
		claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": "Tested."})
	})
	// The check reads a file outside the host sandbox's allowlist.
	outside := filepath.Join(t.TempDir(), "outside-allowlist.txt")
	writeTestFile(t, outside, "fixture")
	commitInitialFile(h)
	script := filepath.Join(h.repo, "check.sh")
	writeTestFile(t, script, "#!/bin/sh\n/bin/cat "+shellPath(outside)+" >/dev/null && echo checked\n")
	if err := os.Chmod(script, 0700); err != nil {
		t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", "check.sh")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Add a check")

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals", "--repo", h.repo, "--task", "Run the tests.")
	test := waitForPendingApproval(h, receipt.RequestID, 1)
	if test.Kind != runtime.HostSandboxDenialKind || test.Grant != "./check.sh *" || !grantWarnsAboutWorkerCode(test.GrantRights) {
		t.Fatalf("the review does not offer the pattern with its warning: %+v", test)
	}
	decide(h, test, "allow-worker")

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || len(status.Approvals) != 2 {
		t.Fatalf("want two recorded approvals, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
	if covered := status.Approvals[1]; covered.State != "allowed" || !strings.Contains(covered.Reason, "for this worker") {
		t.Errorf("the matching command was not covered: %+v", covered)
	}
}
