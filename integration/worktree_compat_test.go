package integration

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

// Use the original TUI routes directly to get a real token from either
// service, regardless of which routes the client under test will use.
func legacyCleanup(t *testing.T, h *harness, id, token string) core.CleanupPreview {
	t.Helper()
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(h.stateDir, "tui.sock"))
	}}
	method, path := http.MethodGet, "http://orchestrator/workers/"+id+"/cleanup"
	if token != "" {
		method, path = http.MethodPost, path+"/"+token
	}
	req, err := http.NewRequestWithContext(h.context, method, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var preview core.CleanupPreview
	if token != "" {
		if res.StatusCode != http.StatusConflict {
			t.Fatalf("legacy cleanup of a changed worktree returned %s", res.Status)
		}
		return preview
	}
	if err := json.NewDecoder(res.Body).Decode(&preview); err != nil || preview.Token == "" {
		t.Fatalf("legacy preview = %+v, %v", preview, err)
	}
	return preview
}

func TestWorktreeRemovalAcrossServiceVersions(t *testing.T) {
	for _, action := range []string{"CLI", "MCP", "TUI", "idle", "cleanup", "legacy cleanup"} {
		t.Run(action, func(t *testing.T) {
			h := newSessionFixture(t)
			if action != "legacy cleanup" {
				h.crash()
				older := withBinary(h, olderBinary(t))
				older.startService()
			}
			commitInitialFile(h)
			gitInCheckout(h, h.repo, "config", "core.filemode", "false")
			owner := inClaudeConversation(h, deliveryOwnerSession)
			writer := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing", "--task", independent)
			waitForDeliveryWorkerReady(owner, writer.WorkerID)
			tree := findWritingCheckout(t, cliJSON[listedWorktrees](owner, "list"), writer.WorkerID)
			preview := legacyCleanup(t, h, writer.WorkerID, "")
			path := filepath.Join(tree.Path, "shared.txt")
			if err := os.Chmod(path, 0755); err != nil {
				t.Fatal(err)
			}
			if status := gitInCheckout(h, tree.Path, "status", "--porcelain"); status != "" {
				t.Fatalf("expected Git-clean checkout, got %q", status)
			}

			const update = "better-orchestrator update"
			user := local.UserClientFor(local.SessionInfo{StateDir: h.stateDir, Shared: true})
			switch action {
			case "CLI":
				stdout, stderr, err := cliOutput(owner, "close", writer.WorkerID, "--wait")
				if err == nil || stdout != "" || !strings.Contains(stderr, update) {
					t.Errorf("close = %q, %q, %v", stdout, stderr, err)
				}
			case "MCP":
				expectMCPRequestError(owner, connectMCP(owner), "close_worker", map[string]any{"worker_id": writer.WorkerID}, update)
			case "TUI", "idle":
				closeWorker := user.CloseWorkerResult
				if action == "idle" {
					closeWorker = user.CloseIdleWorkerResult
				}
				result, err := closeWorker(h.context, writer.WorkerID)
				if err == nil || !strings.Contains(err.Error(), update) || result.WorktreeRemoved || result.BranchRemoved {
					t.Errorf("TUI close = %+v, %v", result, err)
				}
			case "cleanup":
				p, err := user.PreviewCleanup(h.context, writer.WorkerID)
				if err == nil || !strings.Contains(err.Error(), update) || p.Token != "" {
					t.Errorf("preview = %+v, %v", p, err)
				}
				result, err := user.RemoveWorktree(h.context, writer.WorkerID, preview.Token)
				if err == nil || !strings.Contains(err.Error(), update) || result.Path != "" {
					t.Errorf("cleanup = %+v, %v", result, err)
				}
			case "legacy cleanup":
				legacyCleanup(t, h, writer.WorkerID, preview.Token)
			}
			if info, err := os.Stat(path); err != nil || info.Mode()&0100 == 0 {
				t.Errorf("lost executable bit: %v, %v", info, err)
			}
			gitInCheckout(h, h.repo, "show-ref", "--verify", "refs/heads/"+tree.Branch)
			findWritingCheckout(t, cliJSON[listedWorktrees](owner, "list"), writer.WorkerID)
		})
	}
}
