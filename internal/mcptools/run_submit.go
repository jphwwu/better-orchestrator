package mcptools

import (
	"context"
	"errors"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const submitDescription = "Submit a task or follow-up with worker_id for a single worker, or run_label for the workers of your conversation with that label. The run result lists receipts or refusals for open workers and counts closed workers. Reuse submission_id to recover earlier receipts, including from workers that have since closed. A run with no open workers and no earlier receipt is refused. Reviewers and verifiers are excluded. " +
	"Apply a profile's independent review and Codex model defaults by naming it on this request. Prefer a Codex family such as astra when choosing the latest version on this request. A message to a working worker queues by default. Set delivery to interrupt to stop the running request and start the message at once, ahead of queued messages: the stopped request ends canceled (canceled_by action interrupt, interrupted_by names the new request, the receipt names it in interrupted_request_id), makes no WIP commit, keeps the writer's partial changes in its worktree and the worker and, where its runtime allows, its session, and gets no check and no review; those run after the new request. When stopping it ends the runtime session (a stalled request, or a runtime that does not answer the stop) and the next session does not resume it (Codex and Claude Code open a new one; OpenCode and Copilot CLI resume it unless the request stalled), the new request starts in a new session with only excerpts and carries context_loss (in the receipt when known in advance, else in its status) naming the stopped request in resend_request_id; the service does not resend that task, so send it again yourself if the work should go on. An idle worker takes interrupt as a normal submit. It is refused for a worker of another conversation and for a worker whose runtime ended its session at an earlier cancel (interrupt_unavailable names what was observed). " +
	"Set delivery to now to send the message into the running turn, which goes on: no request is recorded, the receipt names the running request with sent_into_running_request, and that request's steps, sent_now and review include the message. An idle worker takes now as a normal submit. Now is refused, with nothing sent, for a worker of another conversation, while the running request is being stopped or has no turn that takes messages, and for a runtime that cannot take a message mid-turn (a Claude Code read-only worker without dependency caches, an OpenCode without ACP steering); then interrupt or queue the message. list_workers shows send_now_unavailable and interrupt_unavailable with the reasons."

func addSubmitTool(server *mcp.Server, coordinator Coordinator) {
	mcp.AddTool(server, &mcp.Tool{Name: "submit_request", Description: submitDescription},
		func(ctx context.Context, _ *mcp.CallToolRequest, input core.SubmitInput) (*mcp.CallToolResult, any, error) {
			switch {
			case input.RunLabel != "" && input.WorkerID != "":
				return nil, nil, errors.New("worker_id and run_label exclude each other")
			case input.RunLabel != "":
				result, err := coordinator.SubmitRun(ctx, input)
				return &mcp.CallToolResult{IsError: result.Error != ""}, result, err
			case input.WorkerID == "":
				return nil, nil, errors.New("worker_id or run_label is required")
			default:
				receipt, err := coordinator.Submit(ctx, input)
				return nil, receipt, err
			}
		})
}
