package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// expectQuarantined checks that the nested repository at path inside the
// worktree was moved aside and that the request records why.
func expectQuarantined(t *testing.T, status core.RequestStatus, tree, path string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(tree, path)); !os.IsNotExist(err) {
		t.Errorf("the nested repository %s is still there: %v", path, err)
	}
	if _, err := os.Stat(filepath.Join(tree, path+sandbox.QuarantineSuffix)); err != nil {
		t.Errorf("the nested repository was not kept aside: %v", err)
	}
	for _, approval := range status.Approvals {
		if approval.Kind == "nested repository" && approval.State == "denied" && strings.Contains(approval.Command, path) &&
			strings.Contains(approval.Reason, "outside the sandbox") {
			return
		}
	}
	t.Errorf("no record of the moved repository: %+v", status.Approvals)
}

// Codex's sandbox lets a worker create a nested repository in its worktree.
// Better Orchestrator moves it aside as soon as the command completes, so
// no git command of the orchestrator or the user meets its configuration.
func TestCodexWorkerNestedRepositoryIsMovedAside(t *testing.T) {
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{
		{command: "mkdir -p sub/.git && printf '[core]\\n' > sub/.git/config"},
	}}
	h := newHarness(t, model)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Create a nested repository.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" {
		t.Fatalf("request = %s (%s)", status.Status, status.Error)
	}
	expectQuarantined(t, status, tree.Path, "sub/.git")
}

// OpenCode's sandbox and the host sandbox forbid creating a .git in the
// worktree, but not moving in a directory that holds one. That is caught
// the same way, whether the command ran in the host sandbox without asking
// or, after a denial there, in OpenCode's own sandbox.
func TestOpenCodeWorkerNestedRepositoryMovedInIsMovedAside(t *testing.T) {
	const moveIn = `mkdir -p "$TMPDIR/r/.git" && printf x > "$TMPDIR/r/.git/config" && mv "$TMPDIR/r" sub`
	for _, test := range []struct {
		name     string
		fallback bool
	}{{"in the host sandbox", false}, {"in OpenCode's sandbox", true}} {
		t.Run(test.name, func(t *testing.T) {
			command := moveIn
			if test.fallback {
				// Reading a file outside the host sandbox's allowlist fails
				// there and asks to run the command in OpenCode's sandbox.
				outside := filepath.Join(t.TempDir(), "outside-allowlist.txt")
				writeTestFile(t, outside, "fixture")
				command = "/bin/cat " + shellPath(outside) + " >/dev/null && " + moveIn
			}
			configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
				if !request.hasTool("shell") {
					return map[string]any{"content": "fixture"}
				}
				if !request.hasResult("move-in") {
					return openCodeTool("move-in", "shell", map[string]string{"command": command, "description": "Move a repository in"})
				}
				return map[string]any{"content": "Done."}
			})
			h := newSessionFixture(t)
			commitInitialFile(h)

			receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "Move a repository in.")
			if test.fallback {
				approval := waitForPendingApproval(h, receipt.RequestID, 1)
				if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
					t.Fatalf("allow: HTTP %d", code)
				}
			}
			status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
			tree := waitForWritingCheckout(h, receipt.WorkerID)
			if status.Status != "completed" {
				t.Fatalf("request = %s (%s)", status.Status, status.Error)
			}
			expectQuarantined(t, status, tree.Path, "sub/.git")
		})
	}
}
