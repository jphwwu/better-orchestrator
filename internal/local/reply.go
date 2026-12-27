package local

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// WaitReplyResult carries the text reply with the fields the CLI needs to
// report a failure, cancellation or stall.
type WaitReplyResult struct {
	// Pending decisions explain why a text lookup has no final reply yet.
	// Reading these flags neither issues nor confirms a question event.
	PendingQuestion bool   `json:"pending_question,omitempty"`
	PendingApproval bool   `json:"pending_approval,omitempty"`
	Status          string `json:"status"`
	Reply           string `json:"reply,omitempty"`
	Error           string `json:"error,omitempty"`
	// ModelRefused is as in core.CoordinatorRequest.
	ModelRefused bool `json:"model_refused,omitempty"`
	// Incomplete and CanceledBy are as in core.CoordinatorRequest. An older
	// service sends neither; the status tells an incomplete reply then.
	Incomplete bool               `json:"incomplete,omitempty"`
	CanceledBy *core.CancelSource `json:"canceled_by,omitempty"`
	// WIPCommit and WIPMessage are as in core.CoordinatorRequest.
	WIPCommit  string `json:"wip_commit,omitempty"`
	WIPMessage string `json:"wip_message,omitempty"`
	// InterruptedBy is as in core.CoordinatorRequest.
	InterruptedBy string `json:"interrupted_by,omitempty"`
	// StepLimit and ContextLoss are as in core.CoordinatorRequest. An older
	// service sends neither.
	StepLimit   *core.StepLimit   `json:"step_limit,omitempty"`
	ContextLoss *core.ContextLoss `json:"context_loss,omitempty"`
	// Stalled is set when the wait returned because the request stalled; the
	// status is working then. An older service never sets it.
	Stalled *core.Stall `json:"stalled,omitempty"`
	// AckID confirms the returned stall when the next wait passes it as its
	// ack; until then the stall comes back. An older service never sets it.
	AckID string `json:"ack_id,omitempty"`
}

// ReadReply reads the targeted reply without waiting or confirming it.
func (c *Client) ReadReply(ctx context.Context, requestID string) (WaitReplyResult, error) {
	return c.readTextReply(ctx, "/v2/status/"+url.PathEscape(requestID)+"?reply_only=true&include_tool_groups=true")
}

// WaitReply waits for the reply or a stall. Only a stall carries an ack ID.
func (c *Client) WaitReply(ctx context.Context, requestID string, stall *time.Duration, ack string) (WaitReplyResult, error) {
	query := url.Values{"reply_only": {"true"}, "include_tool_groups": {"true"}, "stall_events": {"true"}}
	if stall != nil {
		query.Set("stall", stall.String())
	}
	confirmQuery(query, ack)

	return c.readTextReply(ctx, "/v2/wait/"+url.PathEscape(requestID)+"?"+query.Encode())
}

func (c *Client) readTextReply(ctx context.Context, path string) (WaitReplyResult, error) {
	// Older services that ignore reply_only send a structured request with
	// a separate check. A text response carries only the prepared reply.
	wire, err := call[struct {
		WaitReplyResult
		Check *core.CheckRun `json:"check"`
	}](ctx, c, http.MethodGet, path, nil)
	return wire.WaitReplyResult.withCheckNotice(wire.Check), err
}

func (result WaitReplyResult) withCheckNotice(check *core.CheckRun) WaitReplyResult {
	result.Reply += check.ReplyNotice()
	return result
}

// textReply uses the same request projection for a targeted read and wait.
func textReply(status core.RequestStatus) WaitReplyResult {
	request := status.CoordinatorResult(false)
	// Keep the first line even if the request's JSON metadata budget would
	// shorten the diagnostic or omit it.
	diagnostic, _, _ := strings.Cut(status.Error, "\n")
	result := WaitReplyResult{
		PendingQuestion: status.HasPendingQuestion(), PendingApproval: status.HasPendingApproval(),
		Status: request.Status, Reply: request.Reply, Error: diagnostic, ModelRefused: request.ModelRefused,
		Incomplete: request.Incomplete, CanceledBy: request.CanceledBy, InterruptedBy: request.InterruptedBy,
		WIPCommit: request.WIPCommit, WIPMessage: request.WIPMessage,
		StepLimit: request.StepLimit, ContextLoss: request.ContextLoss,
		Stalled: stalledReturn(status), AckID: status.AckID,
	}
	return result.withCheckNotice(request.Check)
}

// stalledReturn is the stall a wait --reply returned: the request is still
// working and its stall is reported. A finished request has none.
func stalledReturn(status core.RequestStatus) *core.Stall {
	if core.RequestFinished(status.Status) {
		return nil
	}
	return status.Stalled
}
