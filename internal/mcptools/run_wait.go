package mcptools

import (
	"context"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type runWaitInput struct {
	RunLabel        string `json:"run_label,omitempty" jsonschema:"Run label of the workers to wait for. Without it the wait covers all of your workers, like wait --any."`
	UntilQuiescent  bool   `json:"until_quiescent,omitempty" jsonschema:"Wait until the run is quiescent: no running request, review, verifier, correction round, correction hold or queued follow-up. A repeated bundle, question, stall, rate limit or failure still returns at once."`
	DebounceSeconds *int   `json:"debounce_seconds,omitempty" jsonschema:"Hold finished requests this many seconds after the first of them ended, so close ones come in one return (default 20; 0 returns on the first). Questions, stalls, rate limits and failures are never held."`
	TimeoutSeconds  *int   `json:"timeout_seconds,omitempty" jsonschema:"Stop waiting after this many seconds and return what finished so far with woke_for timeout and busy naming what keeps the run working (default 1800 with until_quiescent, otherwise none; 0 waits without a limit). Set one: a run held only by a confirmed stall or an unanswered question would wait until that request ends."`
	Ack             string `json:"ack,omitempty" jsonschema:"Confirm a bundle_id or ack_id before waiting. Use ack_delivery to confirm without waiting."`
	Brief           bool   `json:"brief,omitempty" jsonschema:"Return entries as one line per request, including step counts, cost, attention events, review verdict and the first line of the reply."`
}

// input is the wait as the service takes it, with this build's defaults.
func (input runWaitInput) input() core.RunWaitInput {
	wait := core.RunWaitInput{RunLabel: input.RunLabel, UntilQuiescent: input.UntilQuiescent, Ack: input.Ack,
		Brief: input.Brief, DebounceSeconds: local.DefaultDebounceSeconds}
	if input.DebounceSeconds != nil {
		wait.DebounceSeconds = *input.DebounceSeconds
	}
	switch {
	case input.TimeoutSeconds != nil:
		wait.TimeoutSeconds = *input.TimeoutSeconds
	case input.UntilQuiescent:
		wait.TimeoutSeconds = local.DefaultRunWaitTimeoutSeconds
	}
	return wait
}

const runWaitDescription = "Wait for a run of your workers (run_label; without it all of your workers) and return a delivery bundle: its finished requests, questions and stalls you have not confirmed, as compact entries (status, reply excerpt with reply_truncated, check and review verdict, questions, stall, cost summary). Use request_status for a whole reply. " +
	"With brief: true, entries are one-line strings with the worker name, request ID, status, step counts, cost summary, attention events, review verdict and first reply line. The name, error and first reply line each fit 200 Unicode code points. A brief bundle fits the byte budget in both lines and full entries stripped of replies and failure details. A full repeat of a brief bundle keeps the same entries and may trim those details to fit. An ack confirms the whole bundle. Read request_status or repeat with brief off before acknowledging if you need the details. " +
	"With until_quiescent the wait returns once the run is quiescent (no running request, review, verifier or correction round, no correction hold, no queued follow-up); without it on any event of the run, held debounce_seconds (default 20) after the first finished request so close ones come together. " +
	"A question, a stall, a rate limit or a failed request returns at once with what has gathered; woke_for says why the wait returned (question, stall, rate_limit, failure, event, quiescent, timeout, repeat). A canceled request or a failed check that starts a correction round does not wake it. " +
	"Process a repeated bundle if you have not handled it yet. Pass its bundle_id as ack on your next wait even when quiescent is true. Alternatively use ack_delivery with that ID as ack_id. Targeted confirmations leave finished entries in a repeat and remove confirmed questions and stalls. Without the ack, the same bundle returns at once with repeat true, including with until_quiescent and after a service restart. " +
	"Quiescent and busy describe the workers in the calling wait's scope at return, including on a repeat. Quiescent is true when busy is empty. Open questions and stalls keep workers busy even when the repeated bundle already includes them. A quiescent run can have more true or newer results awaiting the ack. A return without entries has no bundle_id and needs no ack. " +
	"A reviewer's or verifier's request is listed in its writer's entry (reviews), or, when it ends after the writer's entry went out, as an update entry with update_of naming the writer's request. A bundle follows a byte budget, with an exception for a single oversized entry. With more true, the rest comes with the next wait, without debounce. " +
	"timeout_seconds (default 1800 with until_quiescent) returns what finished so far with woke_for timeout and busy naming what keeps the run working; a confirmed but unanswered question, a confirmed stall or a pending approval keeps the run busy. " +
	"A run label with no worker of yours is refused. Reviewers and verifiers belong to their writer's run; other conversations' and unowned workers are ignored. The call blocks this conversation until it returns. In the shared service the conversation needs its ID (CLAUDE_CODE_SESSION_ID or CODEX_THREAD_ID); against an older service the call says to update the service."

// briefRunWaitResult keeps the bundle metadata and changes only the entries.
type briefRunWaitResult struct {
	core.RunBundle
	Entries []string `json:"entries"`
}

func addRunWaitTool(server *mcp.Server, coordinator Coordinator) {
	mcp.AddTool(server, &mcp.Tool{Name: "wait_for_run", Description: runWaitDescription},
		func(ctx context.Context, _ *mcp.CallToolRequest, input runWaitInput) (*mcp.CallToolResult, any, error) {
			bundle, err := coordinator.WaitRun(ctx, input.input())
			if err != nil {
				return nil, nil, err
			}
			if input.Brief {
				return nil, briefRunWaitResult{RunBundle: bundle, Entries: bundle.BriefLines()}, nil
			}
			return nil, bundle, nil
		})
}

// WaitRun waits for a run of the session's workers. The session's service
// has one coordinating agent: its bundles and confirmations go under the
// session's ID and the wait covers all of the session's workers.
func (p InProcess) WaitRun(ctx context.Context, input core.RunWaitInput) (core.RunBundle, error) {
	input.ProgressChecks = true
	return p.Service.WaitRun(ctx, p.SessionID, true, input)
}
