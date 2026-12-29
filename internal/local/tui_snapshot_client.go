package local

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// SnapshotView is one TUI's last successful refresh. Each new view leaves
// its predecessor intact for commands still in flight.
type SnapshotView struct {
	Data          core.Snapshot
	NoLiveWorkers bool
	// Reset reports that this refresh replaced the previous service snapshot.
	Reset bool

	revision string
	worker   string
	legacy   bool
	order    []string
	workers  map[string]core.Worker
	requests map[string]core.Request
	details  map[string]core.TUIDetails
	replies  map[string]string
	outputs  map[core.TUIToolKey]string
}

// Legacy reports whether the service can only send complete histories.
func (view SnapshotView) Legacy() bool { return view.legacy }

func (view SnapshotView) HasConversation(workerID string) bool {
	return view.legacy || view.worker == workerID
}

func (view SnapshotView) HasOutput(key core.TUIToolKey) bool {
	_, loaded := view.outputs[key]
	return view.legacy || loaded
}

type snapshotViewResponse struct {
	core.Snapshot
	core.TUISnapshotDelta
}

// RefreshSnapshot asks for changes to the worker list, the selected
// conversation and its open tool groups. An older service ignores view=2 and
// replies with the original snapshot, which is still readable.
func (c *Client) RefreshSnapshot(ctx context.Context, previous SnapshotView, worker string, outputs []core.TUIToolKey) (SnapshotView, bool, error) {
	query := url.Values{"view": {"2"}}
	if previous.revision != "" {
		query.Set("since", previous.revision)
	}
	if worker != "" {
		query.Set("worker", worker)
		if worker == previous.worker && previous.revision != "" {
			query.Set("details_since", previous.revision)
		}
	}
	requested := make(map[core.TUIToolKey]bool, len(outputs))
	allLoaded := true
	for _, key := range outputs {
		if requested[key] {
			continue
		}
		requested[key] = true
		subscription := outputSubscription{Key: key}
		if _, loaded := previous.outputs[key]; worker == previous.worker && loaded {
			subscription.Since = previous.revision
		} else {
			allLoaded = false
		}
		value, err := json.Marshal(subscription)
		if err != nil {
			return previous, false, err
		}
		query.Add("output", string(value))
	}

	response, err := call[*snapshotViewResponse](ctx, c, http.MethodGet, "/snapshot?"+query.Encode(), nil)
	if err != nil {
		return previous, false, err
	}
	if response != nil && response.Revision == "" {
		return SnapshotView{Data: response.Snapshot, legacy: true}, true, nil
	}
	if response == nil && worker == previous.worker && allLoaded && len(requested) == len(previous.outputs) {
		return previous, false, nil
	}
	var update core.TUISnapshotDelta
	if response != nil {
		update = response.TUISnapshotDelta
	}
	return previous.apply(update, worker, requested), true, nil
}

func (view SnapshotView) apply(update core.TUISnapshotDelta, worker string, outputs map[core.TUIToolKey]bool) SnapshotView {
	if update.Reset {
		view = SnapshotView{}
	}
	view.Reset = update.Reset
	if update.Revision != "" {
		view.revision = update.Revision
		view.NoLiveWorkers = update.NoLiveWorkers
	}
	if update.WorkerIDs != nil {
		view.order = *update.WorkerIDs
	}
	if update.Metadata != nil {
		view.Data = *update.Metadata
	}

	workers := make(map[string]core.Worker, len(view.order))
	workerList := make([]core.Worker, 0, len(view.order))
	requests := make(map[string]core.Request, len(view.requests))
	for _, id := range view.order {
		w, changed := update.Workers[id]
		if !changed {
			w = view.workers[id]
		}
		workers[id] = w
		workerList = append(workerList, w)
		for _, requestID := range w.RequestIDs {
			r, changed := update.Requests[requestID]
			if !changed {
				r = view.requests[requestID]
			}
			requests[requestID] = r
		}
	}
	view.workers, view.requests = workers, requests

	if worker != view.worker {
		view.details, view.replies, view.outputs = nil, nil, nil
		view.worker = worker
	}
	view.details = applySnapshotRows(view.details, update.Details, requests)
	view.replies = applySnapshotRows(view.replies, update.Replies, requests)

	nextOutputs := make(map[core.TUIToolKey]string, len(outputs))
	for key := range outputs {
		if text, ok := view.outputs[key]; ok {
			nextOutputs[key] = text
		}
	}
	for _, output := range update.Outputs {
		nextOutputs[output.TUIToolKey] = output.Text
	}
	view.outputs = nextOutputs

	for i, w := range workerList {
		if w.ID == worker && view.details[w.LatestRequestID].CheckCommands != nil {
			workerList[i].CheckCommands = slices.Clone(view.details[w.LatestRequestID].CheckCommands)
		}
	}
	view.Data.Workers = workerList
	view.Data.Requests = maps.Clone(requests)
	view.Data.Thinking = make(map[string][]core.ThinkingBlock)
	for id, detail := range view.details {
		r := detail.Request
		if r.WorkerID != worker {
			// Reviews can refer to a different live worker. Keep the summary
			// of that request and attach only the related review.
			r = requests[id]
			r.Review, r.ReviewHistory, r.Correction = detail.Request.Review, detail.Request.ReviewHistory, detail.Request.Correction
		}
		r.ResultRead, r.Reply = requests[id].ResultRead, view.replies[id]
		if len(nextOutputs) > 0 {
			r.ToolGroups = slices.Clone(r.ToolGroups)
			for i := range r.ToolGroups {
				group := &r.ToolGroups[i]
				group.Output = nextOutputs[group.TUIKey(id)]
			}
		}
		view.Data.Requests[id] = r
		if len(detail.Thinking) > 0 {
			view.Data.Thinking[id] = detail.Thinking
		}
	}
	return view
}

func applySnapshotRows[T any](old, updates map[string]T, requests map[string]core.Request) map[string]T {
	rows := make(map[string]T, len(old)+len(updates))
	for id, value := range old {
		if _, live := requests[id]; live {
			rows[id] = value
		}
	}
	maps.Copy(rows, updates)
	return rows
}
