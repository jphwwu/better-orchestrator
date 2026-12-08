package integration

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestInstalledClaudeCodeReadsTheDiffSnapshot(t *testing.T) {
	const readID = "toolu_diff_snapshot"
	var replies atomic.Int32
	var tool atomic.Value
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		number := replies.Add(1)
		var path string
		for _, message := range request.Messages {
			for _, block := range message.Content {
				if path == "" {
					path = snapshotPath(block.Text)
				}
				if block.ToolUseID == readID {
					tool.Store(string(block.Content) + fmt.Sprint(block.IsError))
				}
			}
		}
		if tool.Load() != nil {
			claudeSSE(w, request.Model, number, "end_turn", claudePacket{"type": "text", "text": "Read the snapshot."})
			return
		}
		claudeSSE(w, request.Model, number, "tool_use", claudePacket{
			"type": "tool_use", "id": readID, "name": "Read", "input": claudePacket{"file_path": filepath.Join(path, "committed.patch")},
		})
	})
	first := diffBaseHistory(h)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--diff-base", "HEAD~1", "--task", "Review the last commit.")
	result := cliJSON[core.Request](h, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != "Read the snapshot." {
		t.Fatalf("Claude Code result = %+v", result)
	}
	output, _ := tool.Load().(string)
	if !strings.Contains(output, diffBaseMarker) || !strings.HasSuffix(output, "false") {
		t.Fatalf("Claude Code's Read of the snapshot returned %q, want the patch", output)
	}
	if status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID); status.DiffBase == nil || status.DiffBase.BaseCommit != first {
		t.Fatalf("status diff_base = %+v", status.DiffBase)
	}
}
