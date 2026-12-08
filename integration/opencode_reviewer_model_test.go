package integration

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The fixture OpenCode answers no catalog request, like OpenCode 2.4.6 whose
// /api/model lists nothing, and offers every model but missing/reviewer over
// ACP. Reviewer and verifier models are checked over ACP exactly like a
// worker's.
func TestOpenCodeReviewerModelIsCheckedOverACPLikeAWorkersModel(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_EFFORT_VALUES", "default,low,high")
	t.Setenv("BO_TEST_OPENCODE_EFFORT_CURRENT", "low")
	h := newOpenCodeFixture(t)
	commitInitialFile(h)
	session := connectSession(h, "OpenCode reviewer models")

	// call returns the failure text of a tool call, or "" when it succeeded.
	call := func(name string, arguments map[string]any) string {
		t.Helper()
		result, err := session.CallTool(h.context, &mcp.CallToolParams{Name: name, Arguments: arguments})
		if err != nil {
			return err.Error()
		}
		if !result.IsError {
			return ""
		}
		var text strings.Builder
		for _, block := range result.Content {
			if content, ok := block.(*mcp.TextContent); ok {
				text.WriteString(content.Text)
			}
		}
		return text.String()
	}
	reviewers := func(model, effort string) map[string]any {
		spec := map[string]any{"runtime": "opencode", "model": model}
		if effort != "" {
			spec["effort"] = effort
		}
		return map[string]any{"reviewers": []any{spec}}
	}
	writer := func(id string, reviewer map[string]any) map[string]any {
		return map[string]any{"repository": h.repo, "runtime": "opencode", "role": "writing", "model": "openai/reviewer",
			"task": "Reviewed work.", "submission_id": id, "reviewer": reviewer}
	}

	for name, rejected := range map[string]struct {
		reviewer map[string]any
		want     string
	}{
		"model":    {reviewers("missing/reviewer", ""), `model "missing/reviewer"`},
		"effort":   {reviewers("github-copilot/gemini-4-neon", "extreme"), "extreme"},
		"verifier": {map[string]any{"reviewers": []any{map[string]any{"runtime": "opencode"}}, "verify_findings": true, "verifier": map[string]any{"runtime": "opencode", "model": "missing/reviewer"}}, `model "missing/reviewer"`},
	} {
		message := call("start_worker", writer("reject-"+name, rejected.reviewer))
		if !strings.Contains(message, rejected.want) || !strings.Contains(message, "over ACP") && !strings.Contains(message, "unsupported reasoning effort") {
			t.Fatalf("rejected %s: start_worker = %q, want a rejection naming %s", name, message, rejected.want)
		}
	}
	if workers := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers; len(workers) != 0 {
		t.Fatalf("a rejected reviewer setting left a worker: %+v", workers)
	}

	started := mcpJSON[testReceipt](h, session, "start_worker", writer("accepted-reviewer", reviewers("github-copilot/gemini-4-neon", "default")))
	if done := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": started.RequestID}); done.Status != "completed" {
		t.Fatalf("writer with an OpenCode reviewer = %+v", done)
	}

	// The writer changed nothing, so an accepted model reaches the check for
	// changes, and a rejected one never gets that far.
	review := func(model string) string {
		return call("review_request", map[string]any{"request_id": started.RequestID, "reviewer": map[string]any{"runtime": "opencode", "model": model}})
	}
	if message := review("github-copilot/gemini-4-neon"); !strings.Contains(message, "no changes to review") {
		t.Fatalf("review_request with an offered model = %q", message)
	}
	if message := review("missing/reviewer"); !strings.Contains(message, "over ACP") || strings.Contains(message, "no changes") {
		t.Fatalf("review_request with a rejected model = %q", message)
	}
}
