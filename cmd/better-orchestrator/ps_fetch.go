package main

import (
	"context"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

const (
	psFetchBudget      = 2500 * time.Millisecond
	psFetchConcurrency = 8
)

type psSnapshotResult struct {
	index int
	data  core.Snapshot
	err   error
}

func readPSSnapshots(ctx context.Context, sessions []local.SessionInfo, label string) map[int]psSnapshotResult {
	if len(sessions) == 0 {
		return nil
	}

	// Reserve time for each batch even when every earlier socket stalls.
	// Leave room for discovery, dispatch and draining the results.
	batches := (len(sessions)-1)/psFetchConcurrency + 1
	timeout := min(2*time.Second, (psFetchBudget-250*time.Millisecond)/time.Duration(batches))
	jobs := make(chan int, len(sessions))
	for index := range sessions {
		jobs <- index
	}
	close(jobs)

	// Each job posts at most once, so a caller that times out can return
	// without leaving senders blocked or sharing results with a later call.
	results := make(chan psSnapshotResult, len(sessions))
	for range min(len(sessions), psFetchConcurrency) {
		go func() {
			for index := range jobs {
				if ctx.Err() != nil {
					return
				}
				callCtx, cancel := context.WithTimeout(ctx, timeout)
				data, err := local.UserClientFor(sessions[index]).SnapshotForPS(callCtx, label)
				if callCtx.Err() != nil {
					data, err = core.Snapshot{}, callCtx.Err()
				}
				cancel()
				results <- psSnapshotResult{index: index, data: data, err: err}
			}
		}()
	}

	received := make(map[int]psSnapshotResult, len(sessions))
	for len(received) < len(sessions) {
		select {
		case result := <-results:
			received[result.index] = result
		case <-ctx.Done():
			// Keep any responses already collected by the fetchers.
			for len(results) > 0 {
				result := <-results
				received[result.index] = result
			}
			return received
		}
	}
	return received
}
