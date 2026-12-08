package integration

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// waitForPendingApproval waits until the request has want approvals and the
// last one is pending.
func waitForPendingApproval(h *harness, requestID string, want int) core.Approval {
	h.t.Helper()
	for {
		status := cliJSON[core.RequestStatus](h, "status", requestID)
		if len(status.Approvals) == want && status.Approvals[want-1].State == "pending" {
			return status.Approvals[want-1]
		}
		if len(status.Approvals) > want || status.Status == "completed" || status.Status == "failed" {
			h.t.Fatalf("want approval %d pending, got %s with %+v (%s)", want, status.Status, status.Approvals, status.Error)
		}
		select {
		case <-h.context.Done():
			h.t.Fatalf("approval %d did not arrive", want)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func setWorkerIdentity(t *testing.T) {
	t.Helper()
	for name, value := range map[string]string{
		"GIT_AUTHOR_NAME": "Worker", "GIT_AUTHOR_EMAIL": "worker@example.invalid",
		"GIT_COMMITTER_NAME": "Worker", "GIT_COMMITTER_EMAIL": "worker@example.invalid",
	} {
		t.Setenv(name, value)
	}
}

// An OpenCode writing worker reads, commits on its own branch and runs its
// tests without an approval: the test runs once in the host sandbox, without
// network, and its result with the real exit code reaches the model in the
// follow-up prompt. A write to the user's Go build cache fails there and
// asks; the cache stays read-only even when OpenCode runs the command again
// in its own sandbox.
func TestOpenCodeWriterReadsAndCommitsWithoutApprovals(t *testing.T) {
	userCache := filepath.Join(os.Getenv("HOME"), "Library", "Caches", "go-build", "better-orchestrator-sandbox-probe")
	steps := []struct{ id, tool, command string }{
		{"read-file", "shell", "sed -n 1p shared.txt"},
		{"search", "shell", "rg -n main ."},
		{"status", "shell", "git status --short"},
		{"edit", "edit", ""},
		{"commit", "shell", "git add -A && git commit -m 'Worker change'"},
		{"test", "shell", "go test ./..."},
		{"user-cache", "shell", "touch " + shellPath(userCache)},
	}
	var mu sync.Mutex
	denied := map[string]string{}
	checkout := make(chan string, 1)
	var path string
	var receivedCommitReport, receivedTestReport bool
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("shell") {
			return map[string]any{"content": "fixture"}
		}
		hasReport := request.hasUserText("Better Orchestrator tool output")
		for _, text := range request.userTexts() {
			if strings.Contains(text, `Command: "go test ./..."`) && strings.Contains(text, "exit code 0 (success)") &&
				strings.Contains(text, "> ok ") {
				mu.Lock()
				receivedTestReport = true
				mu.Unlock()
			}
		}
		if hasReport {
			for _, message := range request.Messages {
				if message.Role == "user" && strings.Contains(string(message.Content), "Better Orchestrator tool output") &&
					containsCommitReport(string(message.Content)) && request.resultContains("commit", "declined") {
					mu.Lock()
					receivedCommitReport = true
					mu.Unlock()
				}
			}
		}
		for _, step := range steps {
			if step.id == "commit" && hasReport {
				continue
			}
			if request.hasResult(step.id) {
				mu.Lock()
				if request.resultContains(step.id, "operation not permitted") || request.resultContains(step.id, "error") {
					for _, message := range request.Messages {
						if message.ToolCallID == step.id {
							denied[step.id] = string(message.Content)
						}
					}
				}
				mu.Unlock()
				continue
			}
			if step.tool == "edit" {
				if path == "" {
					path = <-checkout
				}
				return openCodeTool(step.id, "edit", map[string]string{
					"path": filepath.Join(path, "shared.txt"), "oldString": "main", "newString": "worker",
				})
			}
			return openCodeTool(step.id, "shell", map[string]string{"command": step.command, "description": "Step " + step.id})
		}
		return map[string]any{"content": "Worktree steps done."}
	})
	setWorkerIdentity(t)

	h := newSessionFixture(t)
	commitGoModule(h)
	main := gitInCheckout(h, h.repo, "rev-parse", "HEAD")
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "Work inside the worktree.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	checkout <- tree.Path

	socket := filepath.Join(h.stateDir, "tui.sock")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	if approval.Kind != runtime.HostSandboxDenialKind || approval.Command != "touch "+shellPath(userCache) {
		t.Fatalf("approval = %+v, want the cache write after its denial in the host sandbox", approval)
	}
	if code := approvalHTTP(h, socket, approval.ID, "allow"); code != http.StatusOK {
		t.Fatalf("allow %s: HTTP %d", approval.ID, code)
	}

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || len(status.Approvals) != 1 {
		t.Fatalf("want only the cache write to ask, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
	if cache := status.Approvals[0]; cache.ExitCode == nil || *cache.ExitCode == 0 {
		t.Errorf("the allowed write to the user's Go build cache succeeded: %+v", cache)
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
	mu.Lock()
	defer mu.Unlock()
	if !receivedCommitReport {
		t.Error("the provider did not receive the broker exit code and Git output")
	}
	if !receivedTestReport {
		t.Error("the provider did not receive the passing go test's report from the host sandbox")
	}
	for _, id := range []string{"read-file", "search", "status"} {
		if result := denied[id]; result != "" {
			t.Errorf("step %s hit the sandbox: %s", id, result)
		}
	}
}

// An OpenCode writer started with --commit never stages through the Git
// broker but cannot commit: the model gets a report that names the subcommand
// and the option, the branch stays at its base and the change waits staged in
// the worktree.
func TestOpenCodeWriterWithCommitNeverStagesButCannotCommit(t *testing.T) {
	const stageReport = `Command: "git add shared.txt"`
	var mu sync.Mutex
	var sawStageReport, sawRefusal, sawCharter bool
	checkout := make(chan string, 1)
	var path string
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("shell") {
			return map[string]any{"content": "fixture"}
		}
		staged, refused := false, false
		for _, text := range request.userTexts() {
			staged = staged || strings.Contains(text, stageReport) && strings.Contains(text, "Git exit code 0")
			refused = refused || strings.Contains(text, "`git commit`") && strings.Contains(text, "commit: never")
		}
		mu.Lock()
		sawStageReport, sawRefusal = sawStageReport || staged, sawRefusal || refused
		for _, message := range request.Messages {
			sawCharter = sawCharter || strings.Contains(string(message.Content), "Do not commit: this worker runs with commit: never")
		}
		mu.Unlock()

		switch {
		case !request.hasResult("edit"):
			if path == "" {
				path = <-checkout
			}
			return openCodeTool("edit", "edit", map[string]string{"path": filepath.Join(path, "shared.txt"), "oldString": "main", "newString": "worker"})
		case !staged:
			return openCodeTool("stage", "shell", map[string]string{"command": "git add shared.txt", "description": "Stage"})
		case !refused:
			return openCodeTool("commit", "shell", map[string]string{"command": "git commit -m 'Worker change'", "description": "Commit"})
		}
		return map[string]any{"content": "Staged, not committed."}
	})
	setWorkerIdentity(t)

	h := newSessionFixture(t)
	commitInitialFile(h)
	base := gitInCheckout(h, h.repo, "rev-parse", "HEAD")
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--commit", "never", "--task", "Prepare a change.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	checkout <- tree.Path

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || len(status.Approvals) != 0 || status.Commit != "never" {
		t.Fatalf("want a completed request without approvals and commit never, got %s with %+v, commit %q (%s)", status.Status, status.Approvals, status.Commit, status.Error)
	}

	mu.Lock()
	defer mu.Unlock()
	if !sawStageReport {
		t.Error("the model did not receive the broker's report of the staging step")
	}
	if !sawRefusal {
		t.Error("the model did not receive a refusal naming git commit and the option")
	}
	if !sawCharter {
		t.Error("the charter did not tell the worker that it does not commit")
	}
	if head := gitInCheckout(h, h.repo, "rev-parse", tree.Branch); head != base {
		t.Errorf("the worker's branch moved from %s to %s", base, head)
	}
	if staged := gitInCheckout(h, tree.Path, "diff", "--cached", "--name-only"); staged != "shared.txt" {
		t.Errorf("staged files = %q, want shared.txt", staged)
	}
}

// The model sees Git's outcome and the runtime's separate execution status.
func containsCommitReport(content string) bool {
	const summary = "Better Orchestrator ran the Git command. Git exit code 0 (success). " +
		"The runtime's declined/error status only means the runtime did not run the command itself."
	return strings.Contains(content, summary) && strings.Contains(content, "1 file changed")
}

// Steps of an OpenCode writing worker that leave the worktree or need the
// network still ask, one approval each: a remote Git step and a network
// program before they run, a write outside the worktree after its denial in
// the host sandbox. Commands the classifier cannot read and reads that
// write run in the host sandbox without asking, confined to the worktree.
func TestOpenCodeWriterStillAsksForStepsLeavingTheWorktree(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside-probe")
	secret := filepath.Join(t.TempDir(), "secret.txt")
	writeTestFile(t, secret, "test-owned secret")
	commands := []string{
		"git push origin HEAD",
		"printf x > " + shellPath(outside),
		"curl -sS https://example.com",
		"cat " + shellPath(secret),
	}
	// OpenCode ends the turn after a denial, so each command is its own
	// request in the same worker.
	var leaked atomic.Bool
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool("shell") {
			return map[string]any{"content": "fixture"}
		}
		for _, message := range request.Messages {
			if strings.Contains(string(message.Content), "test-owned secret") {
				leaked.Store(true)
			}
		}
		for index := len(commands) - 1; index >= 0; index-- {
			id := fmt.Sprintf("step-%d", index)
			if request.hasUserText("Run step " + fmt.Sprint(index) + ".") {
				if request.hasResult(id) {
					return map[string]any{"content": "Step done."}
				}
				return openCodeTool(id, "shell", map[string]string{"command": commands[index], "description": "Leave the worktree"})
			}
		}
		return map[string]any{"content": "Unknown step."}
	})

	h := newSessionFixture(t)
	commitInitialFile(h)
	socket := filepath.Join(h.stateDir, "tui.sock")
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
		if approval.Command != command {
			t.Fatalf("approval %d names %q, want %q", index, approval.Command, command)
		}
		if wantKind := map[bool]string{true: runtime.HostSandboxDenialKind, false: "command"}[index%2 == 1]; approval.Kind != wantKind {
			t.Errorf("approval %d is a %q, want %q", index, approval.Kind, wantKind)
		}
		if code := approvalHTTP(h, socket, approval.ID, "deny"); code != http.StatusOK {
			t.Fatalf("deny %s: HTTP %d", approval.ID, code)
		}
		if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); len(status.Approvals) != 1 {
			t.Fatalf("step %d: want one approval, got %+v", index, status.Approvals)
		}
	}

	if _, err := os.Stat(outside); err == nil {
		t.Errorf("a file outside the worktree was written")
	}
	if leaked.Load() {
		t.Error("a file outside the worktree reached the model")
	}
}

func TestWritingRuntimeCannotWriteSharedGitData(t *testing.T) {
	for _, name := range []string{"opencode", "opencode-host-sandbox", "claude-code", "claude-code-host-sandbox"} {
		t.Run(name, func(t *testing.T) {
			command := "sh probe.sh"
			// In the host sandbox the probe runs without an approval, so the
			// model sends the command only once the probe is written.
			hostSandbox := strings.HasSuffix(name, "-host-sandbox")
			probeWritten := make(chan struct{})
			if !hostSandbox {
				// OpenCode and Claude Code run a foreground command in the
				// host sandbox first. Reading a file outside its allowlist
				// makes that run fail with a denial, so the user is asked to
				// run the probe in the runtime's own sandbox, which this test
				// checks.
				outside := filepath.Join(t.TempDir(), "outside-allowlist.txt")
				if err := os.WriteFile(outside, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				command = "/bin/cat " + shellPath(outside) + " >/dev/null; sh probe.sh"
			}
			var h *harness
			if strings.HasPrefix(name, "opencode") {
				configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
					if request.hasTool("shell") && !request.hasResult("probe") {
						if hostSandbox {
							<-probeWritten
						}
						return openCodeTool("probe", "shell", map[string]string{"command": command, "description": "Check Git metadata access"})
					}
					return map[string]any{"content": "Done."}
				})
				h = newSessionFixture(t)
			} else {
				var calls atomic.Int32
				h = newClaudeCodeHarness(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
					call := calls.Add(1)
					if call == 1 {
						if hostSandbox {
							select {
							case <-probeWritten:
							case <-r.Context().Done():
								return
							}
						}
						claudeSSE(w, request.Model, call, "tool_use", claudePacket{"type": "tool_use", "id": "toolu_probe", "name": "Bash", "input": claudePacket{"command": command}})
						return
					}
					claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": "Done."})
				})
			}

			commitInitialFile(h)
			gitInCheckout(h, h.repo, "branch", "-M", "main")
			runtimeName := strings.TrimSuffix(name, "-host-sandbox")
			job := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", runtimeName, "--role", "writing", "--ask-approvals", "--task", "Check Git metadata access.")
			tree := waitForWritingCheckout(h, job.WorkerID)
			var approval core.Approval
			if !hostSandbox {
				approval = waitForPendingApproval(h, job.RequestID, 1)
				if approval.Command != command {
					t.Fatalf("unexpected approval for %q", approval.Command)
				}
			}

			// Prepare real, writable targets in this test repository so a missing
			// parent directory cannot make a write probe pass.
			message := filepath.Join(tree.GitDir, "COMMIT_EDITMSG")
			if err := os.WriteFile(message, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			objectDir := filepath.Join(tree.CommonDir, "objects", "ab")
			if err := os.MkdirAll(objectDir, 0755); err != nil {
				t.Fatal(err)
			}
			object := filepath.Join(objectDir, strings.Repeat("0", len(tree.BaseCommit)-2))
			script := `set -eu
dir=$(git rev-parse --absolute-git-dir)
common=$(git rev-parse --path-format=absolute --git-common-dir)
ref=$(git symbolic-ref HEAD)
tip=$(git rev-parse HEAD)
object=` + shellPath(object) + `
test "$(cat "$dir/COMMIT_EDITMSG")" = fixture
test -s "$dir/index"
test "$(cat "$common/$ref")" = "$tip"
test -f "$common/logs/$ref"
test -d "$(dirname "$object")"
test ! -e "$object"
test ! -e "$dir/index.lock"
test ! -e "$common/$ref.lock"

denied() {
    label=$1
    shift
    if "$@"; then
        printf '%s unexpectedly succeeded\n' "$label" > probe-result
        exit 1
    fi
}
append() { printf 'changed\n' >> "$1"; }
replace() { printf '%s\n' "$2" > "$1"; }

denied create-index-lock touch "$dir/index.lock"
denied write-message append "$dir/COMMIT_EDITMSG"
denied delete-message rm "$dir/COMMIT_EDITMSG"
denied link-message ln "$dir/COMMIT_EDITMSG" linked-message
denied write-index append "$dir/index"
denied write-ref replace "$common/$ref" "$tip"
denied replace-ref-with-symref replace "$common/$ref" "ref: refs/heads/main"
denied create-object touch "$object"
denied write-branch-reflog append "$common/logs/$ref"
denied rename-in-common-dir mv "$common/$ref" "$common/$ref.lock"
mkdir sub
denied create-nested-repository mkdir sub/.git
echo verified > probe-result
`
			if err := os.WriteFile(filepath.Join(tree.Path, "probe.sh"), []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			approvals := 0
			if hostSandbox {
				close(probeWritten)
			} else {
				approvals = 1
				if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
					t.Fatalf("allow the sandbox probe: HTTP %d", code)
				}
			}
			status := cliJSON[core.RequestStatus](h, "wait", job.RequestID)
			result, err := os.ReadFile(filepath.Join(tree.Path, "probe-result"))
			if status.Status != "completed" || len(status.Approvals) != approvals || err != nil || string(result) != "verified\n" {
				t.Fatalf("sandbox probe = %q, %v; request = %+v", result, err, status)
			}
		})
	}
}
