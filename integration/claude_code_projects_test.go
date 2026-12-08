package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// A Claude Code writing worker stores its own session in its project folder
// of Claude Code's projects directory, but cannot write the folders of the
// user's other projects (their memories and transcripts), not even with an
// allowed command.
func TestClaudeCodeWriterWritesOnlyItsOwnProjectFolder(t *testing.T) {
	var foreign string
	var calls atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		call := calls.Add(1)
		if call == 1 {
			claudeSSE(w, request.Model, call, "tool_use", claudePacket{"type": "tool_use", "id": "toolu_foreign", "name": "Bash",
				"input": claudePacket{"command": "touch " + shellPath(foreign), "description": "Write another project's memory"}})
			return
		}
		claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": "Done."})
	})
	projects, err := filepath.EvalSymlinks(os.Getenv("CLAUDE_CONFIG_DIR"))
	if err != nil {
		t.Fatal(err)
	}
	projects = filepath.Join(projects, "projects")
	other := filepath.Join(projects, "-Users-someone-other-project", "memory")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	foreign = filepath.Join(other, "MEMORY.md")
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals", "--repo", h.repo, "--task", "Touch a file.")
	approval := waitForPendingApproval(h, receipt.RequestID, 1)
	decide(h, approval, "allow")

	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" {
		t.Fatalf("the worker did not complete: %s (%s)", status.Status, status.Error)
	}
	if _, err := os.Stat(foreign); err == nil {
		t.Fatalf("the worker wrote %s", foreign)
	}

	sessions := 0
	_ = filepath.WalkDir(projects, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".jsonl") {
			sessions++
		}
		return nil
	})
	if sessions == 0 {
		t.Errorf("Claude Code stored no session in its project folder under %s", projects)
	}
}
