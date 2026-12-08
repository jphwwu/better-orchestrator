package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type recoveredRequest struct {
	testRequest
	Task       string
	Sequence   int
	ToolGroups []struct {
		Call, Output, Status string
		TurnID               string `json:"turn_id"`
		ItemID               string `json:"item_id"`
	} `json:"tool_groups"`
}

func TestCrashRestoresHistoryAndReceiptsWithoutReplayingWork(t *testing.T) {
	const firstTask = "Remember the project name."
	const firstReply = "The project is Nimbus."
	const activeTask = "Append one attempt."
	const queuedTask = "A question sent while busy"
	const marker = "recorded-output"
	var restoredContext atomic.Bool
	var attempts atomic.Int32
	var unexpected atomic.Int32

	model := func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Input []struct {
				Role, Type string
				Content    []struct{ Text string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		var task string
		var receivedOutput bool
		var history strings.Builder
		for _, item := range payload.Input {
			for _, part := range item.Content {
				history.WriteString(part.Text)
			}
			if item.Role == "user" && len(item.Content) > 0 {
				task = taskWithoutRevision(item.Content[len(item.Content)-1].Text)
				receivedOutput = false
			}
			if item.Type == "function_call_output" {
				receivedOutput = true
			}
		}
		switch {
		case task == firstTask:
			conversationReply(w, "original", firstReply)
		case task == activeTask && !receivedOutput:
			attempt := attempts.Add(1)
			if attempt == 2 {
				context := history.String()
				restoredContext.Store(strings.Contains(context, firstReply) && strings.Contains(context, marker) && strings.Contains(context, "interrupted"))
			}
			command := "printf x >> attempts; printf '%s-%s\\n' recorded output"
			if attempt == 1 {
				command = "for i in 1 2 3 4 5 6 7 8 9 10; do test -f emit && break; sleep 0.2; done; " + command
				command += "; for i in 1 2 3 4 5 6 7 8 9 10; do test -f release && break; sleep 1; done"
			}
			args, _ := json.Marshal(map[string]any{"cmd": command, "login": false, "yield_time_ms": 20000})
			writeResponse(w, "append", map[string]any{"id": "append", "type": "function_call", "call_id": "append", "name": "exec_command", "arguments": string(args)})
		case task == activeTask:
			conversationReply(w, "retried", "Retry finished.")
		default:
			unexpected.Add(1)
			conversationReply(w, "unexpected", "Unexpected execution.")
		}
	}

	h := newHarness(t, http.HandlerFunc(model))
	commitInitialFile(h)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", firstTask, "--submission-id", "start-once")
	if previous := cliJSON[testRequest](h, "wait", first.RequestID); previous.Reply != firstReply {
		t.Fatalf("first reply = %+v", previous)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), first.WorkerID)
	active := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", activeTask, "--submission-id", "append-once")
	live := openTerminalAt(h, 45, 120)
	live.expect(h.context, t, "▸ exec")
	live.typeKeys(t, "\x1b[1;3B\x1b\r")
	live.expect(h.context, t, "Result running")
	if err := os.WriteFile(filepath.Join(tree.Path, "emit"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	live.expect(h.context, t, marker)
	live.typeKeys(t, queuedTask+"\r")
	live.expect(h.context, t, "User · queued")
	if got := readFile(t, filepath.Join(tree.Path, "attempts")); got != "x" {
		t.Fatalf("first effect = %q", got)
	}

	// An output delta shown live may still be in the service's coalesced disk write.
	time.Sleep(500 * time.Millisecond)
	live.detach(h.context, t)
	h.crash()
	moved := tree.Path + ".aside"
	if err := os.Rename(tree.Path, moved); err != nil {
		t.Fatal(err)
	}

	h.startService()
	session := connectMCP(h)
	status := mcpJSON[recoveredRequest](h, session, "wait_for_reply", map[string]any{"request_id": active.RequestID, "include_tool_groups": true})
	if status.testReceipt != active || status.Status != "interrupted" || status.Sequence != 2 || len(status.ToolGroups) != 1 {
		t.Fatalf("recovered request = %+v", status)
	}
	group := status.ToolGroups[0]
	if group.Output != marker+"\n" || group.Status != "interrupted" || group.TurnID == "" || group.ItemID == "" {
		t.Fatalf("recovered group = %+v", group)
	}

	duplicate := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": first.WorkerID, "task": activeTask, "submission_id": "append-once"})
	duplicateStart := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{"repository": h.repo, "role": "writing", "task": firstTask, "submission_id": "start-once"})
	if duplicate != active || duplicateStart != first {
		t.Fatalf("receipts changed: %+v %+v", duplicateStart, duplicate)
	}

	workers := cliJSON[struct {
		Workers []struct {
			IDs []string `json:"request_ids"`
		}
	}](h, "list")
	if len(workers.Workers) != 1 || len(workers.Workers[0].IDs) != 3 || !slices.Equal(workers.Workers[0].IDs[:2], []string{first.RequestID, active.RequestID}) {
		t.Fatalf("recovered history = %+v", workers)
	}
	queued := cliJSON[recoveredRequest](h, "wait", workers.Workers[0].IDs[2])
	if queued.Sequence != 3 || queued.Task != queuedTask || queued.Sender != "user" || queued.Status != "interrupted" {
		t.Fatalf("recovered queued request = %+v", queued)
	}
	terminal := openTerminalAt(h, 45, 120)
	terminal.expect(h.context, t, "User · interrupted")
	terminal.expect(h.context, t, firstReply)
	terminal.expect(h.context, t, "Coordinating agent · interrupted")
	// The interrupted request is folded into its summary; open it, then its group.
	terminal.typeKeys(t, "\x1b[1;3B\x1b\r")
	terminal.expect(h.context, t, "▾ 1 step")
	terminal.typeKeys(t, "\x1b[1;3B\x1b\r")
	terminal.expect(h.context, t, "Result interrupted")
	terminal.expect(h.context, t, marker)
	if attempts.Load() != 1 || unexpected.Load() != 0 {
		t.Fatalf("work replayed: attempts=%d, unexpected=%d", attempts.Load(), unexpected.Load())
	}

	if err := os.Rename(moved, tree.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree.Path, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	retry := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", activeTask, "--submission-id", "explicit-second-attempt")
	result := cliJSON[recoveredRequest](h, "wait", retry.RequestID)
	if result.Status != "completed" || result.Reply != "Retry finished." || retry == active || result.Sequence != 4 {
		t.Fatalf("fresh request failed: %+v", result)
	}
	if got := readFile(t, filepath.Join(tree.Path, "attempts")); strings.TrimSpace(got) != "xx" || unexpected.Load() != 0 {
		t.Fatalf("effects = %q, unexpected executions = %d", got, unexpected.Load())
	}
	if !restoredContext.Load() {
		t.Fatal("the new turn lost the previous reply and interrupted tool output")
	}
}

func TestCrashExpiresTheDisplayedApproval(t *testing.T) {
	release := make(chan struct{})
	close(release)
	model := func(w http.ResponseWriter, r *http.Request) {
		requestTestApproval(w, r, release, "stale", "Test approval recovery")
	}
	h := newHarness(t, http.HandlerFunc(model))
	commitInitialFile(h)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Request permission.")
	terminal := openTerminal(h)
	terminal.expect(h.context, t, "F4 review ")
	id := requireApprovalState(h, receipt, "pending")
	terminal.detach(h.context, t)

	h.crash()
	h.startService()
	if expired := requireApprovalState(h, receipt, "expired"); expired != id {
		t.Fatalf("approval ID changed after restart: %s -> %s", id, expired)
	}
	result := cliJSON[testRequest](h, "wait", receipt.RequestID)
	if result.Status != "interrupted" {
		t.Fatalf("recovered approval request: %+v", result)
	}
}

func (h *harness) crash() {
	h.t.Helper()
	if err := h.service.Process.Kill(); err != nil {
		h.t.Fatal(err)
	}
	_ = h.service.Wait()
}

func TestCrashRetainsPartialWorkerReply(t *testing.T) {
	const partial = "The migration completed step one."
	release := make(chan struct{})
	model := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"response.created","response":{"id":"stream" }}`,
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"answer","type":"message","role":"assistant","content":[],"status":"in_progress"}}`,
			`{"type":"response.content_part.added","item_id":"answer","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
			`{"type":"response.output_text.delta","item_id":"answer","output_index":0,"content_index":0,"delta":"The migration completed step one."}`,
		}
		for _, event := range events {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}
	h := newHarness(t, http.HandlerFunc(model))
	defer close(release)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Describe progress.")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if status := cliJSON[testRequest](h, "status", receipt.RequestID); status.Reply == partial {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing live partial worker reply")
		}
		time.Sleep(40 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	h.crash()
	h.startService()
	result := cliJSON[testRequest](h, "wait", receipt.RequestID)
	if result.Status != "interrupted" || result.Reply != partial {
		t.Fatalf("lost interrupted reply: %+v", result)
	}
}
