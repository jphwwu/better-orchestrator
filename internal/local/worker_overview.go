package local

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const workerOverviewPath = "/ps"

// SnapshotForPS reads the worker overview from the user socket. Services
// predating the route use the original snapshot within the same deadline.
func (c *Client) SnapshotForPS(ctx context.Context, label string) (core.Snapshot, error) {
	path := workerOverviewPath
	if label != "" {
		path += "?" + url.Values{"run": {label}}.Encode()
	}
	view, err := call[core.WorkerOverview](ctx, c, http.MethodGet, path, nil)
	if ctx.Err() != nil {
		return core.Snapshot{}, ctx.Err()
	}
	if errors.Is(err, errOlderService) {
		legacy, err := c.SnapshotForRun(ctx, label)
		if ctx.Err() != nil {
			return core.Snapshot{}, ctx.Err()
		}
		if err != nil {
			return core.Snapshot{}, err
		}
		if legacy.Workers == nil {
			return core.Snapshot{}, errors.New("legacy snapshot is missing its workers array")
		}
		view = legacy.WorkerOverview()
	} else if err != nil {
		return core.Snapshot{}, err
	}
	if view.Workers == nil {
		return core.Snapshot{}, errors.New("worker overview is missing its workers array")
	}
	return view.Snapshot(), nil
}
