package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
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

func TestInstalledClaudeCodeNavigatesLargeDiffSnapshot(t *testing.T) {
	const indexID = "toolu_snapshot_index"
	const readID = "toolu_snapshot_range"
	const chosen = "z-focus.txt"
	const firstLine = "selected path begins"
	const lastLine = "selected path ends"
	const longStart = "start of the long line"
	const longEnd = "end of the long line"
	const padding = "padding from an earlier file\n"
	const reply = "The selected file was reviewed."
	indexRow := regexp.MustCompile(`\{[^\n]*?\}`)
	var replies atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		number := replies.Add(1)
		finish := func(answer string) {
			claudeSSE(w, request.Model, number, "end_turn", claudePacket{"type": "text", "text": answer})
		}
		var path, task string
		for _, message := range request.Messages {
			for _, block := range message.Content {
				if directory := snapshotPath(block.Text); directory != "" {
					path, task = directory, block.Text
				}
			}
		}
		if _, _, ok := claudeToolResult(request, readID+"_0"); ok {
			for i, markers := range [][]string{{"+" + firstLine}, {longStart, longEnd}, {"+" + lastLine}} {
				text, refused, found := claudeToolResult(request, fmt.Sprintf("%s_%d", readID, i))
				if !found || refused || strings.Contains(text, strings.TrimSpace(padding)) {
					t.Errorf("Claude Code's range %d returned %q, found=%t, refused=%t", i, text, found, refused)
					finish("Range read failed.")
					return
				}
				for _, marker := range markers {
					if !strings.Contains(text, marker) {
						t.Errorf("Claude Code's range %d lacks %q", i, marker)
					}
				}
			}
			finish(reply)
			return
		}
		if text, refused, ok := claudeToolResult(request, indexID); ok {
			rows := indexRow.FindAllString(text, -1)
			wantFiles := []string{"committed.patch", "committed.patch.long-lines", "committed.patch"}
			if refused || len(rows) != len(wantFiles) {
				t.Errorf("Claude Code's index search did not return three selected ranges: %q, refused=%t", text, refused)
				finish("Index search failed.")
				return
			}
			var calls []claudePacket
			for i, row := range rows {
				var entry struct {
					File          string
					Offset, Limit int
					Path          string
				}
				if json.Unmarshal([]byte(row), &entry) != nil || entry.File != wantFiles[i] || entry.Path != chosen ||
					entry.Offset < 1 || entry.Limit < 1 || (entry.File == "committed.patch" && entry.Offset <= 9000) {
					t.Errorf("Claude Code's index search returned an invalid range: %q", row)
					finish("Index search failed.")
					return
				}
				calls = append(calls, claudePacket{
					"type": "tool_use", "id": fmt.Sprintf("%s_%d", readID, i), "name": "Read",
					"input": claudePacket{"file_path": filepath.Join(path, entry.File), "offset": entry.Offset, "limit": entry.Limit},
				})
			}
			claudeSSE(w, request.Model, number, "tool_use", calls...)
			return
		}
		for _, want := range []string{"file-index.jsonl", "Glob", "Grep", "Read", "plan mode", "Do not invoke Bash or Git",
			"write a plan or other files", "permission mode change", "state any paths or areas you left unreviewed"} {
			if !strings.Contains(task, want) {
				t.Errorf("review task lacks %q", want)
			}
		}
		claudeSSE(w, request.Model, number, "tool_use", claudePacket{
			"type": "tool_use", "id": indexID, "name": "Grep",
			"input": claudePacket{"path": filepath.Join(path, "file-index.jsonl"), "pattern": "z-focus[.]txt", "output_mode": "content"},
		})
	})
	base := commitInitialFile(h)
	writeClaudeTestFile(t, filepath.Join(h.repo, "a-large.txt"), strings.Repeat(padding, 10000))
	longLine := longStart + strings.Repeat(" long content", 180) + " " + longEnd
	writeClaudeTestFile(t, filepath.Join(h.repo, chosen), firstLine+"\n"+longLine+"\n"+lastLine+"\n")
	gitInCheckout(h, h.repo, "add", "a-large.txt", chosen)
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add large patch")

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--diff-base", base,
		"--task", "Review the change. Start with "+chosen+".")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" || result.Reply != reply {
		t.Fatalf("Claude Code result = %+v", result)
	}
}
