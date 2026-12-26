package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestRequestStatusAndWaitKeepLargeToolOutputOutOfDefaultJSON(t *testing.T) {
	// Use a short path for the service and private MCP session sockets.
	root, err := os.MkdirTemp("/tmp", "bo-status-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	ctx, cancel := context.WithTimeout(t.Context(), eventDeadline)
	t.Cleanup(cancel)

	state := filepath.Join(root, "state")
	h := &harness{
		t: t, context: ctx, binary: suiteBinary, repo: root, stateDir: state,
		env: append(os.Environ(), "BETTER_ORCHESTRATOR_STATE_DIR="+state, "BETTER_ORCHESTRATOR_NO_AUTOSTART=1"),
	}
	request := longStatusRequest()
	writeStatusHistory(t, state, root, request)
	writeStatusHistory(t, filepath.Join(state, "sessions", "compact"), root, request)
	h.startService()

	type fields = map[string]json.RawMessage
	shared := connectMCP(h)
	private := connectSession(h, "Compact status test", "--session", "compact")
	for _, command := range []string{"status", "wait"} {
		t.Run("CLI "+command, func(t *testing.T) {
			compact := cliJSON[fields](h, command, request.RequestID)
			full := cliJSON[fields](h, command, request.RequestID, "--tool-groups")
			assertStatusFields(t, request, compact, full)
			whole := cliJSON[fields](h, command, request.RequestID, "--full")
			assertStatusField(t, whole["task"], request.Task)
			if _, ok := whole["task_truncated"]; ok {
				t.Fatal("--full still reports task_truncated")
			}
		})
	}
	for _, server := range []struct {
		name string
		call func(string, map[string]any) fields
	}{
		{"shared MCP", func(tool string, input map[string]any) fields { return mcpJSON[fields](h, shared, tool, input) }},
		{"private MCP", func(tool string, input map[string]any) fields { return mcpJSON[fields](h, private, tool, input) }},
	} {
		for _, tool := range []string{"request_status", "wait_for_reply"} {
			t.Run(server.name+" "+tool, func(t *testing.T) {
				input := map[string]any{"request_id": request.RequestID}
				compact := server.call(tool, input)
				input["include_tool_groups"] = true
				full := server.call(tool, input)
				assertStatusFields(t, request, compact, full)
				whole := server.call(tool, map[string]any{"request_id": request.RequestID, "include_task": true})
				assertStatusField(t, whole["task"], request.Task)
				if _, ok := whole["task_truncated"]; ok {
					t.Fatal("include_task still reports task_truncated")
				}
			})
		}
	}
}

func longStatusRequest() core.Request {
	const requestID = "request_compact"
	head := core.RequestRevision{Head: "start-revision"}
	finished := core.RequestRevision{Head: "finished-revision"}
	now := time.Now()
	success := 0
	request := core.Request{
		Receipt: core.Receipt{WorkerID: "worker_compact", RequestID: requestID, Runtime: core.RuntimeCodex},
		Sender:  core.Coordinator, Sequence: 1, Status: "completed",
		Task: strings.Repeat("Task text. ", 3_000), Reply: strings.Repeat("Reply text. ", 3_000),
		Revision: head, FinishedRevision: finished, StartedAt: now, FinishedAt: now.Add(3 * time.Second),
		ToolGroups: []core.ToolGroup{
			{Kind: "exec", Call: "make lint", Status: "failed", Outcome: core.OutcomeFailed, Output: strings.Repeat("log line.\n", 50_000)},
			{Kind: "exec", Call: "go test ./...", Status: "completed", Outcome: core.OutcomeRan, ExitCode: &success, TestedRevision: finished},
		},
		Correction: &core.CorrectionLoop{
			Limit: 10, StopReason: "round limit reached",
			Rounds: []core.CorrectionRound{{WriterRequestID: requestID}},
		},
	}
	review := func(message string) core.Review {
		findings := []core.ReviewFinding{{Message: message, File: "main.go", Line: 5}}
		return core.Review{
			WriterRequestID: requestID, Revision: finished, Status: "findings", Findings: findings,
			Reviewers: []core.ReviewerResult{{Runtime: core.RuntimeCodex, Status: "findings", Findings: findings}},
		}
	}
	current := review(strings.Repeat("x", 11_000))
	request.Review = &current
	for range 10 {
		request.ReviewHistory = append(request.ReviewHistory, review(strings.Repeat("Archived finding. ", 1_000)))
	}

	return request
}

func writeStatusHistory(t *testing.T, state, repo string, request core.Request) {
	t.Helper()
	record := struct {
		Worker  core.Worker  `json:"worker"`
		Request core.Request `json:"request"`
	}{
		Worker: core.Worker{
			ID: request.WorkerID, Repository: repo, Role: "writing", Runtime: core.RuntimeCodex,
			ModelSettings: worker.ModelSettings{Model: "fixture-model", Effort: "high"},
			Worktree:      &core.Worktree{Path: repo},
		},
		Request: request,
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, request.RequestID+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func assertStatusFields(t *testing.T, request core.Request, compact, full map[string]json.RawMessage) {
	t.Helper()
	assertStatusField(t, compact["review_outcome"], "stopped: round limit reached")
	assertStatusField(t, full["review_outcome"], "stopped: round limit reached")

	assertStatusField(t, compact["task"], string([]rune(request.Task)[:core.TaskExcerptLength]))
	assertStatusField(t, compact["task_truncated"], true)
	assertStatusField(t, full["task"], string([]rune(request.Task)[:core.TaskExcerptLength]))
	assertStatusField(t, compact["reply"], request.Reply)
	assertStatusField(t, compact["status"], request.Status)
	assertStatusField(t, compact["model"], "fixture-model")
	assertStatusField(t, compact["effort"], "high")
	assertStatusField(t, compact["revision"], request.Revision)
	assertStatusField(t, compact["finished_revision"], request.FinishedRevision)
	compactReview := *request.Review
	compactReview.Reviewers = slices.Clone(request.Review.Reviewers)
	compactReview.Reviewers[0].Findings = nil
	assertStatusField(t, compact["review"], compactReview)
	assertStatusField(t, full["review"], request.Review)
	assertStatusField(t, compact["correction"], request.Correction)
	assertStatusField(t, compact["step_summary"], map[string]any{
		"steps": 2, "duration_ms": 3_000, "failed_steps": 1, "denied": 0,
		"latest_test":           core.TestResult{Result: "passed", Revision: request.FinishedRevision},
		"ordinary_failed_steps": 1,
		"failures": []map[string]string{{
			"command": "make lint", "error": "no error message recognized", "reason": "no error message recognized",
			"sandbox_evidence": "no_evidence",
			"next_check":       "Check the command output, working directory, and inputs with current permissions.",
		}},
	})
	if _, ok := compact["tool_groups"]; ok {
		t.Fatal("default JSON includes tool groups")
	}

	history := make([]map[string]any, 0, len(request.ReviewHistory))
	for round := range request.ReviewHistory {
		history = append(history, map[string]any{"round": round, "verdict": "findings", "finding_count": 1})
	}
	assertStatusField(t, compact["review_history"], history)
	assertStatusField(t, full["review_history"], request.ReviewHistory)
	assertStatusField(t, full["tool_groups"], request.ToolGroups)

	delete(compact, "task")
	delete(compact, "reply")
	data, err := json.Marshal(compact)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) >= 20_000 {
		t.Fatalf("default metadata is %d bytes, want fewer than 20,000", len(data))
	}
}

func assertStatusField(t *testing.T, got json.RawMessage, want any) {
	t.Helper()
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var actual, expected any
	if err := json.Unmarshal(got, &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("status field differs from %T fixture (got %d JSON bytes, want %d)", want, len(got), len(data))
	}
}
