package local

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// EventWaiter waits for the first of several requests to finish, ask a
// question or stall.
type EventWaiter interface {
	WaitFirst(ctx context.Context, requestIDs []string, includeToolGroups bool, stall *time.Duration, ack string) (core.CoordinatorRequest, error)
	Status(context.Context, string, bool) (core.CoordinatorRequest, error)
}

// MaxWaitTimeoutSeconds is the longest wait timeout accepted: one day.
const MaxWaitTimeoutSeconds = 24 * 60 * 60

// ErrWaitTimeout reports that a wait that prints only a reply ended before the
// request did.
var ErrWaitTimeout = errors.New("wait timed out")

// ErrStallLimit refuses a wait's stall limit outside 0 to one day.
var ErrStallLimit = errors.New("the stall limit of a wait must be between 0 (no stall returns) and 24h")

// WaitForRequests waits like WaitFirst. A positive timeout that expires first
// reads the first request's status without issuing an ack, even if it just
// finished. WaitTimedOut marks a still running request. The caller's deadline
// can expire before the service receives the incoming ack.
func WaitForRequests(ctx context.Context, waiter EventWaiter, requestIDs []string, includeToolGroups bool, stall *time.Duration, timeout time.Duration, ack string) (core.CoordinatorRequest, error) {
	if len(requestIDs) == 0 {
		return core.CoordinatorRequest{}, errors.New("name at least one request to wait for")
	}
	if stall != nil && (*stall < 0 || *stall > core.MaxStallLimit) {
		return core.CoordinatorRequest{}, ErrStallLimit
	}
	if timeout <= 0 {
		return waiter.WaitFirst(ctx, requestIDs, includeToolGroups, stall, ack)
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := waiter.WaitFirst(waitCtx, requestIDs, includeToolGroups, stall, ack)
	if err == nil || ctx.Err() != nil || !errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		return result, err
	}

	result, err = waiter.Status(ctx, requestIDs[0], includeToolGroups)
	if err != nil {
		return result, err
	}
	result.WaitTimedOut = !core.RequestFinished(result.Status)

	return result, nil
}

// WaitFirst waits for a result, question or stall. Never fall back to a
// route that delivers a finished request on send.
func (c *Client) WaitFirst(ctx context.Context, requestIDs []string, includeToolGroups bool, stall *time.Duration, ack string) (core.CoordinatorRequest, error) {
	query := url.Values{"ids": {strings.Join(requestIDs, ",")}, "progress_checks": {"true"}}
	if includeToolGroups {
		query.Set("include_tool_groups", "true")
	}
	if stall != nil {
		query.Set("stall", stall.String())
	}
	confirmQuery(query, ack)

	return c.requestResult(ctx, "/v2/waits?"+query.Encode(), includeToolGroups)
}
