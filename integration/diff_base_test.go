package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const diffBaseMarker = "diff-base-marker-line"

var diffSnapshotInTask = regexp.MustCompile(`files in (\S+)\. They compare`)

// diffBaseHistory gives the checkout two commits and returns the first. The
// second adds diffBaseMarker to shared.txt, and an uncommitted file follows.
func diffBaseHistory(h *harness) string {
	h.t.Helper()
	first := commitInitialFile(h)
	if err := os.WriteFile(filepath.Join(h.repo, "shared.txt"), []byte("main\n"+diffBaseMarker+"\n"), 0600); err != nil {
		h.t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-am", "Add the marker line")
	if err := os.WriteFile(filepath.Join(h.repo, "scratch.txt"), []byte("untracked work\n"), 0600); err != nil {
		h.t.Fatal(err)
	}
	return first
}

type diffBaseStatus struct {
	core.RequestStatus
	ToolGroups []struct {
		Call, Output, Status string
	} `json:"tool_groups"`
}

// snapshotPath finds the snapshot directory in the task a scripted model got.
func snapshotPath(text string) string {
	match := diffSnapshotInTask.FindStringSubmatch(text)
	if match == nil {
		return ""
	}
	return match[1]
}

func TestInstalledCodexReadsTheDiffSnapshot(t *testing.T) {
	const readCall = "read-snapshot"
	var seen strings.Builder
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []struct {
				Type    string
				Role    string
				CallID  string `json:"call_id"`
				Output  string
				Content []struct{ Text string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		var path string
		for _, item := range request.Input {
			for _, content := range item.Content {
				if item.Role == "user" && path == "" {
					path = snapshotPath(content.Text)
					seen.WriteString(content.Text)
				}
			}
			if item.Type == "function_call_output" && item.CallID == readCall {
				scriptedReply(w, r)
				return
			}
		}

		arguments, _ := json.Marshal(map[string]string{"cmd": "cat " + path + "/committed.patch " + path + "/commits.txt"})
		writeResponse(w, readCall, map[string]any{
			"id": readCall, "type": "function_call", "name": "exec_command", "call_id": readCall, "arguments": string(arguments),
		})
	}))
	first := diffBaseHistory(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "read-only", "--diff-base", "HEAD~1", "--task", "Review the last commit.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("request = %+v", result)
	}

	status := cliJSON[diffBaseStatus](h, "status", receipt.RequestID, "--tool-groups")
	diff := status.DiffBase
	if diff == nil || diff.BaseCommit != first || diff.HeadCommit != gitInCheckout(h, h.repo, "rev-parse", "HEAD") || diff.Ref != "HEAD~1" {
		t.Fatalf("status diff_base = %+v, want base %s", diff, first)
	}
	if len(status.ToolGroups) != 1 || status.ToolGroups[0].Status != "completed" ||
		!strings.Contains(status.ToolGroups[0].Output, "+"+diffBaseMarker) || !strings.Contains(status.ToolGroups[0].Output, "Add the marker line") {
		t.Fatalf("Codex did not read the patch and the log: %+v", status.ToolGroups)
	}
	if text := seen.String(); !strings.Contains(text, "Review the last commit.") || !strings.Contains(text, first) {
		t.Fatalf("task = %q, want the preamble naming the base before the task", text)
	}
	if _, err := os.Stat(filepath.Join(diff.Snapshot, "changes.json")); err != nil {
		t.Fatal(err)
	}
}

func TestDiffBaseRejectsWritersAndUnknownRefsBeforeAnyWorkerExists(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	diffBaseHistory(h)
	session := connectMCP(h)

	output, err := h.command("start", "--repo", h.repo, "--role", "writing", "--diff-base", "HEAD~1", "--task", "Write.").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "diff_base applies only to read-only workers") || !strings.Contains(string(output), "base") {
		t.Fatalf("CLI writing start = %v: %s", err, output)
	}
	expectMCPRequestError(h, session, "start_worker", map[string]any{"repository": h.repo, "role": "writing", "diff_base": "HEAD~1", "task": "Write."},
		"diff_base applies only to read-only workers")
	if output, err := h.command("start", "--repo", h.repo, "--diff-base", "origin/nowhere", "--task", "Review.").CombinedOutput(); err == nil || !strings.Contains(string(output), `"origin/nowhere"`) {
		t.Fatalf("CLI unknown ref = %v: %s", err, output)
	}
	expectMCPRequestError(h, session, "start_worker", map[string]any{"repository": h.repo, "diff_base": "origin/nowhere", "task": "Review."}, `"origin/nowhere"`)

	if workers := cliJSON[core.WorkerList](h, "list").Workers; len(workers) != 0 {
		t.Fatalf("a rejected start created workers: %+v", workers)
	}
	if entries, _ := filepath.Glob(filepath.Join(h.stateDir, ".review-*")); len(entries) != 0 {
		t.Fatalf("a rejected start left snapshots: %v", entries)
	}
}

func TestDiffBaseSnapshotCoversBinariesBudgetAndCloseThroughMCP(t *testing.T) {
	h := inClaudeConversation(newHarness(t, http.HandlerFunc(scriptedReply)), deliveryOwnerSession)
	base := diffBaseHistory(h)
	// A binary file and a text file larger than the review budget, committed after the base.
	if err := os.WriteFile(filepath.Join(h.repo, "image.png"), []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.repo, "huge.txt"), []byte(strings.Repeat("x", 9<<20)), 0600); err != nil {
		t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", "image.png", "huge.txt")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add a binary and a huge file")
	session := connectSession(h, "Owner", "--session", "diff-base-close")

	preview := mcpJSON[core.WorkerStartPreview](h, session, "preview_worker_start", map[string]any{"repository": h.repo, "diff_base": base})
	if preview.DiffBase == nil || preview.DiffBase.BaseCommit != base || preview.DiffBase.HeadCommit != gitInCheckout(h, h.repo, "rev-parse", "HEAD") {
		t.Fatalf("preview diff_base = %+v", preview.DiffBase)
	}
	receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{"repository": h.repo, "diff_base": base, "task": "Review."})
	if result := mcpJSON[testRequest](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID}); result.Status != "completed" {
		t.Fatalf("request = %+v", result)
	}

	status := mcpJSON[diffBaseStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	diff := status.DiffBase
	if diff == nil || diff.Snapshot == "" || !strings.Contains(diff.Incomplete, "too large") {
		t.Fatalf("status diff_base = %+v, want an incomplete note for the budget", diff)
	}
	manifest := readFile(t, filepath.Join(diff.Snapshot, "changes.json"))
	for _, want := range []string{"image.png", "image/png", `"incomplete"`, `"diff_base"`, base} {
		if !strings.Contains(manifest, want) {
			t.Errorf("changes.json lacks %q:\n%.2000s", want, manifest)
		}
	}
	if log := readFile(t, filepath.Join(diff.Snapshot, "commits.txt")); !strings.Contains(log, "Add the marker line") || !strings.Contains(log, "Add a binary and a huge file") {
		t.Errorf("commits.txt = %q", log)
	}
	if patch := readFile(t, filepath.Join(diff.Snapshot, "unstaged.patch")); patch != "" {
		t.Errorf("unstaged.patch = %q, want empty", patch)
	}

	mcpJSON[map[string]any](h, session, "close_worker", map[string]any{"worker_id": receipt.WorkerID})
	pollUntil(t, func() bool {
		_, err := os.Stat(diff.Snapshot)
		return os.IsNotExist(err)
	})
	if entries, _ := filepath.Glob(filepath.Join(h.stateDir, ".review-*")); len(entries) != 0 {
		t.Fatal(fmt.Sprint("snapshot directories after close_worker: ", entries))
	}
}

func TestDiffBaseCommitFilesThroughMCP(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	base := diffBaseHistory(h)
	for name, content := range map[string]string{"shared.txt": "third\n", "excluded.txt": "hidden\n"} {
		if err := os.WriteFile(filepath.Join(h.repo, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	gitInCheckout(h, h.repo, "add", "shared.txt", "excluded.txt")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Update both")
	gitInCheckout(h, h.repo, "add", "scratch.txt")

	session := connectMCP(h)
	args := map[string]any{"repository": h.repo, "diff_base": base, "diff_commit_files": true, "diff_paths": []string{":(exclude)excluded.txt"}}
	preview := mcpJSON[core.WorkerStartPreview](h, session, "preview_worker_start", args)
	if preview.DiffBase == nil || !preview.DiffBase.CommitFiles {
		t.Fatalf("preview = %+v", preview)
	}
	args["task"] = "Review."
	receipt := mcpJSON[testReceipt](h, session, "start_worker", args)
	if result := mcpJSON[testRequest](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID}); result.Status != "completed" {
		t.Fatalf("request = %+v", result)
	}
	status := mcpJSON[diffBaseStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	if status.DiffBase == nil || !status.DiffBase.CommitFiles || status.DiffBase.Incomplete != "" {
		t.Fatalf("status diff_base = %+v", status.DiffBase)
	}
	log := readFile(t, filepath.Join(status.DiffBase.Snapshot, "commits.txt"))
	newer, older, ok := strings.Cut(log, "Add the marker line")
	if !ok || !strings.Contains(newer, "Update both") || !strings.Contains(newer, "M\tshared.txt\n") || !strings.Contains(older, "M\tshared.txt\n") ||
		strings.Contains(log, "excluded.txt") || strings.Contains(log, "scratch.txt") {
		t.Errorf("commits.txt = %q", log)
	}
}
