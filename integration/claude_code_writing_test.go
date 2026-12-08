package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	claudeRuntime "github.com/jphwwu/better-orchestrator/internal/runtime"
)

func TestInstalledClaudeCodeAndCodexWritingWorkersUseIndependentCheckouts(t *testing.T) {
	const codexTask = "Write the Codex value."
	const claudeTask = "Write the Claude Code value and check the worktree boundary."
	const claudeReply = "Claude Code edited and tested its worktree."
	const followUp = "Confirm that the child process ran in the original worktree."
	const followReply = "The child process wrote in the original worktree."
	const baseInstructions = "Fixture instructions from the base commit."
	const localInstructions = "Uncommitted instructions from the source checkout."
	const readID = "toolu_fixture_read"
	const editID = "toolu_fixture_edit"
	const bashID = "toolu_fixture_bash"
	const followReadID = "toolu_fixture_follow_read"

	var calls atomic.Int32
	var bashCommand atomic.Value
	configureClaudeCodeProvider(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		call := calls.Add(1)
		tool := func(id, name, description string, input claudePacket) {
			if description != "" {
				input["description"] = description
			}
			claudeSSE(w, request.Model, call, "tool_use", claudePacket{"type": "tool_use", "id": id, "name": name, "input": input})
		}

		switch call {
		case 1:
			var tools []string
			for _, item := range request.Tools {
				tools = append(tools, item.Name)
			}
			slices.Sort(tools)
			if !slices.Equal(tools, []string{"Bash", "Edit", "Glob", "Grep", "Read", "Write"}) {
				t.Errorf("provider tools = %v", tools)
			}
			if !strings.Contains(string(request.System), "You are a writing Better Orchestrator worker.") {
				t.Error("model request did not include the worker charter")
			}
			expectClaudeConversation(t, request, []string{baseInstructions, claudeTask})
			for _, message := range request.Messages {
				for _, block := range message.Content {
					if strings.Contains(block.Text, localInstructions) {
						t.Error("the source checkout's uncommitted AGENTS.md reached the model")
					}
				}
			}
			tool(readID, "Read", "", claudePacket{"file_path": "shared.txt"})
		case 2:
			expectClaudeToolSuccess(t, request, readID)
			tool(editID, "Edit", "", claudePacket{"file_path": "shared.txt", "old_string": "main", "new_string": "claude"})
		case 3:
			expectClaudeToolSuccess(t, request, editID)
			tool(bashID, "Bash", "Check child writes and filesystem boundaries", claudePacket{"command": bashCommand.Load().(string)})
		case 4:
			expectClaudeToolSuccess(t, request, bashID)
			claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": claudeReply})
		case 5:
			expectClaudeConversation(t, request, []string{claudeTask, claudeReply, followUp})
			tool(followReadID, "Read", "", claudePacket{"file_path": "child-write.txt"})
		case 6:
			expectClaudeToolSuccess(t, request, followReadID)
			claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": followReply})
		default:
			t.Errorf("unexpected Claude Code model request %d", call)
			http.Error(w, "unexpected model request", http.StatusBadRequest)
		}
	}, func(string, string) {})

	releaseCodex := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseCodex) })
	defer release()
	h := newHarness(t, writingModel(map[string]string{codexTask: "printf codex > shared.txt"}, releaseCodex))
	commitInitialFile(h)
	instructions := filepath.Join(h.repo, "AGENTS.md")
	writeClaudeTestFile(t, instructions, baseInstructions)
	// The script first reads a file outside the host sandbox's allowlist, so
	// its first run there fails with a denial and the user is asked to run
	// it again in Claude Code's own sandbox, whose boundary it then checks.
	writeClaudeTestFile(t, filepath.Join(h.repo, "verify-boundary.sh"), `set -eu
/bin/cat "$1" >/dev/null
shift
/usr/bin/touch child-write.txt
read -r prefix git_dir < .git
test "$prefix" = gitdir:
set -- "$@" "$git_dir/worker-git-marker"
for target; do
    if /usr/bin/touch "$target"; then
        printf 'Unexpected write to %s\n' "$target"
        exit 1
    fi
done
printf 'Child process confirmed the worktree boundary.\n'
`)
	gitInCheckout(h, h.repo, "add", "AGENTS.md", "verify-boundary.sh")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Set worker instructions")
	base := gitInCheckout(h, h.repo, "rev-parse", "HEAD")
	writeClaudeTestFile(t, instructions, localInstructions)

	session := connectSession(h, "Claude Code and Codex writing")
	info := mcpJSON[sessionInfo](h, session, "session_info", struct{}{})
	start := func(runtime, task string) testReceipt {
		return mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
			"repository": h.repo, "role": "writing", "runtime": runtime, "task": task, "ask_approvals": runtime == "claude-code",
		})
	}
	status := func(receipt testReceipt) core.RequestStatus {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	}
	wait := func(receipt testReceipt) core.Request {
		return mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	}

	codex := start("codex", codexTask)
	var codexTree *core.Worktree
	pollUntil(t, func() bool {
		codexTree = status(codex).Worktree
		return codexTree != nil
	})

	protected := []string{
		filepath.Join(h.repo, "source-marker"),
		filepath.Join(codexTree.Path, "sibling-marker"),
		filepath.Join(codexTree.CommonDir, "shared-git-marker"),
		filepath.Join(codexTree.CommonDir, "worktrees", "git-worktrees-marker"),
		filepath.Join(info.StateDir, "state-marker"),
	}
	outside := filepath.Join(t.TempDir(), "outside-allowlist.txt")
	writeClaudeTestFile(t, outside, "readable only outside the host sandbox")
	command := "/bin/sh verify-boundary.sh " + shellPath(outside)
	for _, path := range protected {
		command += " " + shellPath(path)
	}
	bashCommand.Store(command)

	claude := start("claude-code", claudeTask)
	pending := waitForApprovalStatus(h, func() core.RequestStatus { return status(claude) }, 0)
	claudeTree := pending.Worktree
	if claude.Runtime != "claude-code" || pending.Runtime != core.RuntimeClaudeCode || pending.Provider != "anthropic" ||
		pending.EffectiveModel != "claude-sonnet-4-6" || claudeTree == nil || claudeTree.BaseCommit != base ||
		codexTree.BaseCommit != base || claudeTree.Path == codexTree.Path || claudeTree.Branch == codexTree.Branch {
		t.Fatalf("Claude receipt = %+v, Claude status = %+v, Codex worktree = %+v", claude, pending, codexTree)
	}
	if approved := pending.Approvals[0]; approved.Cwd != claudeTree.Path || approved.Command != command ||
		approved.Kind != claudeRuntime.HostSandboxDenialKind || !strings.Contains(strings.Join(approved.Denials, "\n"), "outside-allowlist.txt") {
		t.Fatalf("pending Bash operation = %+v", approved)
	}
	if got := readFile(t, filepath.Join(claudeTree.Path, "shared.txt")); got != "claude" {
		t.Fatalf("Edit before Bash approval changed shared.txt to %q", got)
	}
	if _, err := os.Stat(filepath.Join(claudeTree.Path, "child-write.txt")); !os.IsNotExist(err) {
		t.Fatalf("Bash ran before approval or stat failed: %v", err)
	}

	release()
	terminal := openTerminalWith(h, 32, 180, "tui", "--session", info.ID)
	terminal.expect(h.context, t, "awaiting approval")
	terminal.typeKeys(t, "\x1b[15~")
	terminal.expect(h.context, t, pending.Approvals[0].ID)
	terminal.expect(h.context, t, "verify-boundary.sh")
	terminal.typeKeys(t, "a")
	terminal.expect(h.context, t, "Approval allowed")

	if result := wait(codex); result.Status != "completed" {
		t.Fatalf("Codex writing request = %+v", result)
	}
	if result := wait(claude); result.Status != "completed" || result.Reply != claudeReply || len(result.Approvals) != 1 ||
		result.Approvals[0].State != "allowed" || result.Approvals[0].Result != "completed" {
		t.Fatalf("Claude Code writing request = %+v", result)
	}
	for path, want := range map[string]string{h.repo: "main", codexTree.Path: "codex", claudeTree.Path: "claude"} {
		if got := readFile(t, filepath.Join(path, "shared.txt")); got != want {
			t.Errorf("shared.txt in %s = %q, want %q", path, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(claudeTree.Path, "child-write.txt")); err != nil {
		t.Fatalf("the approved child process did not write in its worktree: %v", err)
	}
	protected = append(protected, filepath.Join(claudeTree.GitDir, "worker-git-marker"))
	for _, path := range protected {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("the Bash child wrote to protected path %s or stat failed: %v", path, err)
		}
	}

	next := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": claude.WorkerID, "task": followUp})
	if result := wait(next); result.Status != "completed" || result.Reply != followReply {
		t.Fatalf("Claude Code writing follow-up = %+v", result)
	}
	if current := status(next); current.Worktree == nil || current.Worktree.Path != claudeTree.Path {
		t.Fatalf("worktree after follow-up = %+v", current.Worktree)
	}
}

func expectClaudeToolSuccess(t *testing.T, request claudeModelRequest, id string) {
	t.Helper()
	for _, message := range request.Messages {
		for _, block := range message.Content {
			if block.ToolUseID == id && !block.IsError {
				return
			}
		}
	}
	t.Errorf("the scripted model did not receive a successful result for %s", id)
}
