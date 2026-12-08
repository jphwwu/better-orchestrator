package local

import (
	"context"
	"errors"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// RequestWaiter is what WaitWithTimeout needs from a coordinator.
type RequestWaiter interface {
	Wait(context.Context, string, bool) (core.CoordinatorRequest, error)
	Status(context.Context, string, bool) (core.CoordinatorRequest, error)
}

// ErrWaitTimeout reports that a wait that prints only a reply ended before the
// request did.
var ErrWaitTimeout = errors.New("wait timed out")

// WaitWithTimeout waits for a request like Wait. When timeout is positive and
// expires first, it returns the request's status with WaitTimedOut set, and
// no error. The deadline lives on the caller's side, so a service that is
// still running an older build needs no support for it: the caller cancels
// the call and reads the status itself. A request that finished in the same
// moment is returned as a normal result.
func WaitWithTimeout(ctx context.Context, waiter RequestWaiter, requestID string, includeToolGroups bool, timeout time.Duration) (core.CoordinatorRequest, error) {
	if timeout <= 0 {
		return waiter.Wait(ctx, requestID, includeToolGroups)
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := waiter.Wait(waitCtx, requestID, includeToolGroups)
	if err == nil || ctx.Err() != nil || !errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		return result, err
	}

	result, err = waiter.Status(ctx, requestID, includeToolGroups)
	if err != nil {
		return result, err
	}
	result.WaitTimedOut = !requestFinished(result.Status)

	return result, nil
}

func requestFinished(status string) bool {
	switch status {
	case "completed", "failed", "canceled", "interrupted":
		return true
	}

	return false
}
