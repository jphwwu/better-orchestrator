package local

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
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
// returns the first request's status with WaitTimedOut set, and no error; the
// deadline lives on the caller's side, and the ack was applied all the same.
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

// OlderServiceNotice is told once per process when the shared service is too
// old to return stalls itself; the CLI prints it on stderr.
var OlderServiceNotice = func(string) {}

const olderStallNotice = "the shared service runs an older build without stall returns; this wait watches the request's " +
	"model_silence instead, which shows only after the silence threshold. Update the service: better-orchestrator update"

// WaitFirst waits for the first of the requests to finish, ask a question or
// stall: its runtime silent for longer than stall, or the worker's stall limit
// when stall is nil; a zero stall returns no stalls. A returned stall or
// question carries an ack ID and comes back until a wait passes it as ack. A
// service that predates stalls is waited on request by request instead
// (waitFirstOnOlderService).
func (c *Client) WaitFirst(ctx context.Context, requestIDs []string, includeToolGroups bool, stall *time.Duration, ack string) (core.CoordinatorRequest, error) {
	query := url.Values{"ids": {strings.Join(requestIDs, ",")}}
	if includeToolGroups {
		query.Set("include_tool_groups", "true")
	}
	if stall != nil {
		query.Set("stall", stall.String())
	}
	confirmQuery(query, ack)

	raw, err := call[json.RawMessage](ctx, c, http.MethodGet, "/waits?"+query.Encode(), nil)
	if errors.Is(err, errOlderService) {
		return c.waitFirstOnOlderService(ctx, requestIDs, includeToolGroups, stall)
	}
	if err != nil {
		return core.CoordinatorRequest{}, err
	}

	return decodeRequestResult(raw, includeToolGroups, false)
}

// returnedOlderStalls holds, per request, when the silence began whose stall
// a wait of this process returned from an older service. A later wait returns
// only a new silence, as the service does with stall episodes.
var returnedOlderStalls sync.Map

// olderStallTolerance absorbs the whole seconds model_silence reports in.
const olderStallTolerance = 3 * time.Second

// firstReturnOfOlderStall reports whether the silence that began at began is
// one no earlier wait of this process returned, and records it.
func firstReturnOfOlderStall(requestID string, began time.Time) bool {
	if previous, found := returnedOlderStalls.Load(requestID); found {
		if gap := began.Sub(previous.(time.Time)); gap < olderStallTolerance && gap > -olderStallTolerance {
			return false
		}
	}
	returnedOlderStalls.Store(requestID, began)
	return true
}

// keptOlderAnswers holds, per request ID, an answer an older service gave a
// wait of this process that returned another request first. The older service
// marks an answer returned, so it would not give it again; the next wait on
// that request returns it instead.
var keptOlderAnswers sync.Map

// takeKeptOlderAnswer returns and forgets a kept answer for one of the
// requests, in their order.
func takeKeptOlderAnswer(requestIDs []string) (core.CoordinatorRequest, bool) {
	for _, id := range requestIDs {
		if kept, found := keptOlderAnswers.LoadAndDelete(id); found {
			return kept.(core.CoordinatorRequest), true
		}
	}
	return core.CoordinatorRequest{}, false
}

// waitFirstOnOlderService waits on each request through the older wait route
// and returns the first answer. Answers of the other requests that arrive
// until their waits stopped are kept for the next wait. With a stall limit it
// also reads each request's model_silence every few seconds and returns a
// request whose silence passed the limit.
func (c *Client) waitFirstOnOlderService(ctx context.Context, requestIDs []string, includeToolGroups bool, stall *time.Duration) (core.CoordinatorRequest, error) {
	if kept, found := takeKeptOlderAnswer(requestIDs); found {
		return kept, nil
	}

	ctx, cancel := context.WithCancel(ctx)
	type answer struct {
		result core.CoordinatorRequest
		err    error
	}
	answers := make(chan answer, len(requestIDs))
	var waits sync.WaitGroup
	for _, id := range requestIDs {
		waits.Go(func() {
			result, err := c.Wait(ctx, id, includeToolGroups)
			answers <- answer{result, err}
		})
	}
	defer func() {
		// Stop the other waits and keep what they still got.
		cancel()
		waits.Wait()
		close(answers)
		for late := range answers {
			if late.err == nil {
				keptOlderAnswers.Store(late.result.RequestID, late.result)
			}
		}
	}()

	var poll <-chan time.Time
	if stall != nil && *stall > 0 {
		OlderServiceNotice(olderStallNotice)
		ticker := time.NewTicker(min(*stall, 5*time.Second))
		defer ticker.Stop()
		poll = ticker.C
	}

	for {
		select {
		case first := <-answers:
			return first.result, first.err
		case <-poll:
			for _, id := range requestIDs {
				status, err := c.Status(ctx, id, includeToolGroups)
				if err != nil || core.RequestFinished(status.Status) || status.ModelSilence == nil {
					continue
				}
				quiet := time.Duration(status.ModelSilence.Seconds) * time.Second
				if quiet >= *stall && firstReturnOfOlderStall(id, time.Now().Add(-quiet)) {
					status.Stalled = &core.Stall{Since: time.Now().Add(*stall - quiet), Seconds: status.ModelSilence.Seconds,
						LimitSeconds: int(*stall / time.Second)}
					return status, nil
				}
			}
		case <-ctx.Done():
			return core.CoordinatorRequest{}, ctx.Err()
		}
	}
}
