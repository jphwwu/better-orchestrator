package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// Drive the public CLI and shared MCP against the harness's loopback-only
// provider. The writer edits the real worktree and each reviewer reads its
// own patch before the scripted provider issues a verdict.
func TestCLICorrectionRoundAndLaterEdit(t *testing.T) {
	const finding = `{"verdict":"findings","findings":[{"file":"shared.txt","message":"Use 42 for the answer."}]}`
	steps := []struct{ expect, command, reply string }{
		{"Implement the answer", "printf '41\\n' > shared.txt", ""},
		{"step-1", "", "Implemented."},
		{"Independently review", "cat unstaged.patch", ""},
		{"+41", "", finding},
		{"Use 42 for the answer.", "printf '42\\n' > shared.txt", ""},
		{"step-5", "", "Corrected.\nTest limitations: device tests blocked."},
		{"Independently review", "cat unstaged.patch", ""},
		{"+42", "", `{"verdict":"clean"}`},
	}
	var calls atomic.Int32
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		i := int(calls.Add(1)) - 1
		body, err := io.ReadAll(r.Body)
		if err != nil || i >= len(steps) || !strings.Contains(string(body), steps[i].expect) {
			t.Errorf("unexpected scripted provider request at step %d", i+1)
			http.Error(w, "unexpected scripted turn", http.StatusBadRequest)
			return
		}
		step := steps[i]
		id := fmt.Sprintf("step-%d", i+1)
		if step.command == "" {
			conversationReply(w, id, step.reply)
			return
		}
		args, err := json.Marshal(map[string]any{"cmd": step.command, "login": false})
		if err != nil {
			t.Error(err)
			http.Error(w, "command", http.StatusInternalServerError)
			return
		}
		writeResponse(w, "response-"+id, map[string]any{"id": "function-" + id, "type": "function_call", "name": "exec_command", "call_id": id, "arguments": string(args)})
	}))
	commitInitialFile(h)
	h = inCodexThread(h, deliveryOwnerSession)
	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Implement the answer", "--reviewer-runtime", "codex", "--correction-rounds", "1")
	original := cliJSON[core.Request](h, "wait", writer.RequestID)
	if original.Review == nil {
		t.Fatalf("missing first review: %+v", original)
	}
	first := cliJSON[core.Request](h, "wait", original.Review.ReviewerRequestID)
	if first.Review == nil || first.Review.Status != "findings" || first.Correction == nil || first.Correction.Round != 1 {
		t.Fatalf("first verdict: %+v", first)
	}
	fix := cliJSON[core.Request](h, "wait", first.Correction.Rounds[1].WriterRequestID)
	if fix.WorkerID != writer.WorkerID || fix.Review == nil || fix.Review.ReviewerWorkerID == original.Review.ReviewerWorkerID {
		t.Fatalf("correction missing fresh reviewer: %+v", fix)
	}
	final := cliJSON[core.Request](h, "wait", fix.Review.ReviewerRequestID)
	if final.Review == nil || final.Correction == nil || final.Review.Status != "clean" || final.Correction.StopReason != "clean" || !strings.Contains(final.Reply, "device tests blocked") {
		t.Fatalf("final verdict: %+v", final)
	}

	for _, request := range []core.Request{original, first, fix, final} {
		data, err := os.ReadFile(filepath.Join(h.stateDir, "worker."+request.WorkerID+".json"))
		if err != nil {
			t.Fatal(err)
		}

		var record struct {
			Owner string `json:"worker_owner"`
		}
		if err := json.Unmarshal(data, &record); err != nil || record.Owner != "145f7914d01e96f3859154" || strings.Contains(string(data), deliveryOwnerSession) {
			t.Fatalf("request %s did not retain the hashed Codex owner", request.RequestID)
		}
	}

	session := connectMCP(h)
	inspect := func() core.RequestChanges {
		return mcpJSON[core.RequestChanges](h, session, "request_changes", map[string]any{"request_id": fix.RequestID})
	}
	verified := inspect()
	if verified.ReviewMatch != "verified" {
		t.Fatalf("fresh review: %+v", verified)
	}
	if err := os.WriteFile(filepath.Join(verified.Worktree.Path, "shared.txt"), []byte("43\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if changed := inspect(); changed.ReviewMatch != "stale" || changed.Review.Revision != verified.Review.Revision || calls.Load() != int32(len(steps)) {
		t.Fatalf("review after local edit: %+v", changed)
	}
}
