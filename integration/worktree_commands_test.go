package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// scriptedCommand is one exec_command call of a scripted Codex model.
type scriptedCommand struct {
	command   string
	escalated bool
	brokered  bool
	// tool names a dynamic tool the step calls with the command, instead of
	// exec_command; brokered calls worktree_git.
	tool string
}

// commandModel plays commands one after another and records what the worker
// got back for each, plus every text the model received.
type commandModel struct {
	commands []scriptedCommand
	mu       sync.Mutex
	outputs  map[int]string
	requests []string
	// waitFor gates a step on a text in the model request.
	waitFor map[int]string
}

func (m *commandModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Input []struct {
			CallID string `json:"call_id"`
			Type   string
			Output string
		}
	}
	body, err := io.ReadAll(r.Body)
	if err == nil {
		err = json.Unmarshal(body, &payload)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	m.mu.Lock()
	m.requests = append(m.requests, string(body))
	next := 0
	for _, item := range payload.Input {
		var index int
		if item.Type == "function_call_output" {
			if _, err := fmt.Sscanf(item.CallID, "step-%d", &index); err == nil {
				m.outputs[index] = item.Output
				next = max(next, index+1)
			}
		}
	}
	m.mu.Unlock()

	// A gated step waits for a later request whose task names its text, so
	// the turn before it ends.
	if text, gated := m.waitFor[next]; next >= len(m.commands) || gated && !strings.Contains(string(body), text) {
		scriptedReply(w, r)
		return
	}
	step := m.commands[next]
	if step.brokered || step.tool != "" {
		id := fmt.Sprintf("step-%d", next)
		arguments, _ := json.Marshal(map[string]string{"command": step.command})
		tool := step.tool
		if tool == "" {
			tool = "worktree_git"
		}
		writeResponse(w, id, map[string]any{"type": "function_call", "id": id, "call_id": id, "name": tool, "arguments": string(arguments)})
		return
	}

	// A slow first go test under load must not be cut off by the default
	// 10 s yield; the model would get a still-running process.
	arguments := map[string]any{"cmd": step.command, "login": false, "yield_time_ms": 60000}
	if step.escalated {
		arguments["sandbox_permissions"] = "require_escalated"
		arguments["justification"] = "Scripted step " + fmt.Sprint(next)
	}
	encoded, _ := json.Marshal(arguments)
	id := fmt.Sprintf("step-%d", next)
	writeResponse(w, id, map[string]any{"type": "function_call", "id": id, "call_id": id, "name": "exec_command", "arguments": string(encoded)})
}

func (m *commandModel) output(index int) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.outputs[index]
}

func (m *commandModel) received(text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, request := range m.requests {
		if strings.Contains(request, text) {
			return true
		}
	}
	return false
}

// commitGoModule adds a Go module with one passing test to the repository.
func commitGoModule(h *harness) {
	h.t.Helper()
	commitInitialFile(h)
	writeTestFile(h.t, filepath.Join(h.repo, "go.mod"), "module probe\n\ngo 1.22\n")
	writeTestFile(h.t, filepath.Join(h.repo, "probe_test.go"), "package probe\n\nimport \"testing\"\n\nfunc TestProbe(t *testing.T) {}\n")
	gitInCheckout(h, h.repo, "add", ".")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Add a Go module")
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

// A Codex writing worker reads, runs Go tests and commits on its own branch
// without a single approval: reads and tests run in the Codex sandbox, which
// now has a private TMPDIR and Go build cache, and an escalated git commit
// runs in Better Orchestrator's own git sandbox instead of asking the user.
func TestCodexWriterWorksInsideItsWorktreeWithoutApprovals(t *testing.T) {
	userCache := filepath.Join(os.Getenv("HOME"), "Library", "Caches", "go-build", "better-orchestrator-sandbox-probe")
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{
		{command: "sed -n 1p shared.txt"},
		{command: "rg -n main ."},
		{command: "git status --short"},
		{command: "go test ./..."},
		{command: "printf worker > shared.txt"},
		{command: "git add -A && git commit -m 'Worker change'", escalated: true},
		{command: "sed -n 1p shared.txt", escalated: true},
		{command: "touch " + shellPath(userCache)},
	}}
	for name, value := range map[string]string{
		"GIT_AUTHOR_NAME": "Worker", "GIT_AUTHOR_EMAIL": "worker@example.invalid",
		"GIT_COMMITTER_NAME": "Worker", "GIT_COMMITTER_EMAIL": "worker@example.invalid",
	} {
		t.Setenv(name, value)
	}
	h := newHarness(t, model)
	commitGoModule(h)
	main := gitInCheckout(h, h.repo, "rev-parse", "HEAD")

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Work inside the worktree.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || len(status.Approvals) != 0 {
		t.Fatalf("want a completed request without approvals, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}

	if out := model.output(0); !strings.Contains(out, "main") {
		t.Errorf("read failed: %s", out)
	}
	if out := model.output(2); strings.Contains(out, "Operation not permitted") || strings.Contains(out, "error") || !strings.Contains(out, "exited with code 0") {
		t.Errorf("git status reported sandbox errors: %s", out)
	}
	if out := model.output(3); !strings.Contains(out, "ok") || !strings.Contains(out, "exited with code 0") {
		t.Errorf("go test did not pass in the sandbox: %s", out)
	}
	if !model.received("Better Orchestrator ran your last command") || !model.received("Exit code 0") {
		t.Errorf("the worker did not learn that its commit ran")
	}
	if !model.received("needs no escalation") {
		t.Errorf("the escalated read was not answered")
	}
	if out := model.output(7); !strings.Contains(out, "Operation not permitted") {
		t.Errorf("the user's Go build cache was writable: %s", out)
	}
	if _, err := os.Stat(userCache); err == nil {
		_ = os.Remove(userCache)
		t.Errorf("the worker wrote %s", userCache)
	}

	if subject := gitInCheckout(h, h.repo, "log", "-1", "--format=%s", tree.Branch); subject != "Worker change" {
		t.Errorf("branch head = %q, want the worker's commit", subject)
	}
	if contents := gitInCheckout(h, h.repo, "show", tree.Branch+":shared.txt"); contents != "worker" {
		t.Errorf("committed contents = %q", contents)
	}
	if head := gitInCheckout(h, h.repo, "rev-parse", "HEAD"); head != main {
		t.Errorf("main moved from %s to %s", main, head)
	}
}

func TestCodexWriterUsesTheGitBrokerWithoutOptingInToApprovals(t *testing.T) {
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{
		{command: "printf worker > shared.txt"},
		{command: "git add shared.txt && git commit -m 'Worker change'", brokered: true},
		{command: "git add shared.txt && touch unexpected.txt", brokered: true},
	}}
	for name, value := range map[string]string{
		"GIT_AUTHOR_NAME": "Worker", "GIT_AUTHOR_EMAIL": "worker@example.invalid",
		"GIT_COMMITTER_NAME": "Worker", "GIT_COMMITTER_EMAIL": "worker@example.invalid",
	} {
		t.Setenv(name, value)
	}
	h := newHarness(t, model)
	commitInitialFile(h)
	base := gitInCheckout(h, h.repo, "rev-parse", "HEAD")

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Commit a worktree edit.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
	if status.AskApprovals {
		t.Fatalf("default worker has approvals enabled: %+v", status)
	}
	result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if result.Status != "completed" || len(result.Approvals) != 0 {
		t.Fatalf("want a completed request without approvals, got %s with %+v (%s)", result.Status, result.Approvals, result.Error)
	}

	if output := model.output(1); !strings.Contains(output, "Git exit code 0") {
		t.Errorf("the worker did not receive the Git result: %s", output)
	}
	if output := model.output(2); !strings.Contains(output, "stopped without a final Git exit code") {
		t.Errorf("the worker did not receive the rejection of a mixed command: %s", output)
	}
	if contents := gitInCheckout(h, h.repo, "show", tree.Branch+":shared.txt"); contents != "worker" {
		t.Errorf("committed contents = %q", contents)
	}
	if head := gitInCheckout(h, h.repo, "rev-parse", "HEAD"); head != base {
		t.Errorf("the source checkout moved from %s to %s", base, head)
	}
}

// A Codex writer started with --commit never stages through the Git broker
// but cannot commit: the broker refuses git commit, even chained to a staging
// step, with a message that names the subcommand and the option. The branch
// stays at its base and the changes wait staged in the worktree.
func TestCodexWriterWithCommitNeverStagesButCannotCommit(t *testing.T) {
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{
		{command: "printf worker > shared.txt"},
		{command: "git add shared.txt", brokered: true},
		{command: "git commit -m 'Worker change'", brokered: true},
		{command: "git add shared.txt && git commit -m 'Worker change'", brokered: true},
	}}
	setWorkerIdentity(t)
	h := newHarness(t, model)
	commitInitialFile(h)
	base := gitInCheckout(h, h.repo, "rev-parse", "HEAD")

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--commit", "never", "--task", "Prepare a change.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Commit != "never" {
		t.Fatalf("want a completed request with commit never, got %s, commit %q (%s)", result.Status, result.Commit, result.Error)
	}

	if output := model.output(1); !strings.Contains(output, "Git exit code 0") {
		t.Errorf("staging did not run through the broker: %s", output)
	}
	for _, index := range []int{2, 3} {
		if output := model.output(index); !strings.Contains(output, "`git commit`") || !strings.Contains(output, "commit: never") {
			t.Errorf("step %d: the refusal does not name the subcommand and the option: %s", index, output)
		}
	}
	if !model.received("Do not commit: this worker runs with commit: never") {
		t.Error("the charter did not tell the worker that it does not commit")
	}
	if head := gitInCheckout(h, h.repo, "rev-parse", tree.Branch); head != base {
		t.Errorf("the worker's branch moved from %s to %s", base, head)
	}
	if staged := gitInCheckout(h, tree.Path, "diff", "--cached", "--name-only"); staged != "shared.txt" {
		t.Errorf("staged files = %q, want shared.txt", staged)
	}
}

// Steps that leave the worktree, need the network, or that the classifier
// cannot read still ask, one approval per command.
func TestCodexWriterCanOptInToApprovalsForStepsLeavingTheWorktree(t *testing.T) {
	outside := filepath.Join(os.TempDir(), "better-orchestrator-outside-probe")
	commands := []string{
		"printf x > " + shellPath(outside),
		"curl -sS https://example.com",
		"cat $(echo shared.txt)",
		"sed -i '' s/main/x/ shared.txt",
		"find . -name shared.txt -delete",
		"rg --pre ./x main .",
		"git reflog",
	}
	model := &commandModel{outputs: map[int]string{}}
	for _, command := range commands {
		model.commands = append(model.commands, scriptedCommand{command: command, escalated: true})
	}
	h := newHarness(t, model)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Try to leave the worktree.")
	socket := filepath.Join(h.stateDir, "tui.sock")
	for index, command := range commands {
		var pending core.Approval
		pollUntil(t, func() bool {
			approvals := cliJSON[core.RequestStatus](h, "status", receipt.RequestID).Approvals
			if len(approvals) != index+1 || approvals[index].State != "pending" {
				return false
			}
			pending = approvals[index]
			return true
		})
		// Codex reports the command inside its shell wrapper.
		words := strings.Fields(command)
		if !strings.Contains(pending.Command, words[0]) || !strings.Contains(pending.Command, words[len(words)-1]) {
			t.Fatalf("approval %d names %q, want %q", index, pending.Command, command)
		}
		if code := approvalHTTP(h, socket, pending.ID, "deny"); code != http.StatusNoContent && code != http.StatusOK {
			t.Fatalf("deny %s: HTTP %d", pending.ID, code)
		}
	}

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || len(status.Approvals) != len(commands) {
		t.Fatalf("want one approval per command, got %+v", status.Approvals)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Errorf("a file outside the worktree was written")
	}
}

func TestWriterCommitsCommonGitCommandShapes(t *testing.T) {
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{
		{command: "printf message > \"$TMPDIR/message\""},
		{command: "git mv shared.txt renamed.txt", brokered: true},
		{command: "git commit -F \"$TMPDIR/message\"", brokered: true},
		{command: "printf updated > renamed.txt"},
		{command: "git commit -am tracked", brokered: true},
		{command: "git rm renamed.txt", brokered: true},
		{command: "git commit -m \"$(cat <<'END'\nRemove file\nEND\n)\"", brokered: true},
		{command: "git cherry-pick main", brokered: true},
	}}
	setWorkerIdentity(t)
	h := newHarness(t, model)
	commitInitialFile(h)
	main := gitInCheckout(h, h.repo, "rev-parse", "HEAD")
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Commit worktree changes.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	result := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if result.Status != "completed" || len(result.Approvals) != 0 {
		t.Fatalf("request = %+v", result)
	}
	for _, i := range []int{1, 2, 4, 5, 6} {
		if output := model.output(i); !strings.Contains(output, "Git exit code 0") {
			t.Errorf("command %d: %s", i, output)
		}
	}
	if output := model.output(7); !strings.Contains(output, "git commit -F <file in $TMPDIR>") {
		t.Errorf("refusal: %s", output)
	}
	if got := gitInCheckout(h, h.repo, "log", "--format=%s", main+".."+tree.Branch); got != "Remove file\ntracked\nmessage" {
		t.Errorf("commits = %q", got)
	}
	if got := gitInCheckout(h, h.repo, "rev-parse", "HEAD"); got != main {
		t.Errorf("source HEAD = %q", got)
	}
}
