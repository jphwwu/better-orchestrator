package core

import (
	"crypto/rand"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// TUISnapshotQuery describes the parts of the live view one TUI has loaded.
type TUISnapshotQuery struct {
	Since        string
	WorkerID     string
	DetailsSince string
	Outputs      map[TUIToolKey]string
}

type TUIToolKey struct {
	RequestID string `json:"request_id,omitempty"`
	TurnID    string `json:"turn_id"`
	ItemID    string `json:"item_id"`
}

func (group ToolGroup) TUIKey(requestID string) TUIToolKey {
	return TUIToolKey{RequestID: requestID, TurnID: group.TurnID, ItemID: group.ItemID}
}

type TUIToolOutput struct {
	TUIToolKey
	Text string
}

// TUISnapshotDelta carries upserts. WorkerIDs, when present, replaces the
// worker order. The workers' RequestIDs determine which requests remain live.
type TUISnapshotDelta struct {
	Revision  string                `json:"revision"`
	Reset     bool                  `json:"reset,omitempty"`
	Metadata  *Snapshot             `json:"metadata,omitempty"`
	WorkerIDs *[]string             `json:"worker_ids,omitempty"`
	Workers   map[string]Worker     `json:"worker_updates,omitempty"`
	Requests  map[string]Request    `json:"request_updates,omitempty"`
	Details   map[string]TUIDetails `json:"details,omitempty"`
	Replies   map[string]string     `json:"replies,omitempty"`
	Outputs   []TUIToolOutput       `json:"outputs,omitempty"`

	// NoLiveWorkers confirms that the unfiltered worker list is empty.
	NoLiveWorkers bool `json:"no_live_workers,omitempty"`
}

type TUIDetails struct {
	CheckCommands []string        `json:"check_commands,omitempty"`
	Request       Request         `json:"request"`
	Thinking      []ThinkingBlock `json:"thinking,omitempty"`
}

type tuiRow[T any] struct {
	value   T
	version uint64
}

func (row *tuiRow[T]) observe(value T, revision uint64) {
	if row.version == 0 || !reflect.DeepEqual(row.value, value) {
		*row = tuiRow[T]{value: value, version: revision}
	}
}

func tuiUpsert[T any](rows map[string]tuiRow[T], id string, value T, revision uint64) tuiRow[T] {
	row := rows[id]
	row.observe(value, revision)
	rows[id] = row
	return row
}

func tuiUpdate[T any](updates *map[string]T, id string, row tuiRow[T], since uint64) {
	if row.version > since {
		if *updates == nil {
			*updates = make(map[string]T)
		}
		(*updates)[id] = row.value
	}
}

type tuiSnapshotState struct {
	epoch    string
	revision uint64
	metadata tuiRow[Snapshot]
	order    tuiRow[[]string]
	workers  map[string]tuiRow[Worker]
	requests map[string]tuiRow[Request]
	details  map[string]tuiRow[TUIDetails]
	replies  map[string]tuiRow[string]
	outputs  map[string]map[TUIToolKey]tuiRow[string]
}

func (state *tuiSnapshotState) since(token string) uint64 {
	epoch, version, ok := strings.Cut(token, ".")
	if !ok || epoch != state.epoch {
		return 0
	}
	revision, err := strconv.ParseUint(version, 10, 64)
	if err != nil || revision > state.revision {
		return 0
	}
	return revision
}

// TUISnapshot compares the visible projection under the same lock as its
// writers. It observes streaming updates as well as persisted changes and
// clock-driven worker fields, without encoding the history to detect them.
func (s *Service) TUISnapshot(query TUISnapshotQuery) *TUISnapshotDelta {
	s.mu.Lock()
	defer s.mu.Unlock()

	state := &s.tuiSnapshotState
	if state.epoch == "" {
		*state = tuiSnapshotState{
			epoch: rand.Text(), workers: make(map[string]tuiRow[Worker]), requests: make(map[string]tuiRow[Request]),
			details: make(map[string]tuiRow[TUIDetails]), replies: make(map[string]tuiRow[string]),
			outputs: make(map[string]map[TUIToolKey]tuiRow[string]),
		}
	}
	since, detailsSince := state.since(query.Since), state.since(query.DetailsSince)
	delta := TUISnapshotDelta{Reset: since == 0}
	if delta.Reset {
		detailsSince = 0
	}
	next := state.revision + 1
	s.observeTUISummary(state, &delta, since, next)
	s.observeTUIDetails(state, &delta, query, detailsSince, next)

	if delta.Metadata == nil && delta.WorkerIDs == nil && len(delta.Workers)+len(delta.Requests)+len(delta.Details)+len(delta.Replies)+len(delta.Outputs) == 0 {
		return nil
	}
	state.revision = next
	delta.Revision = state.epoch + "." + strconv.FormatUint(next, 10)
	return &delta
}

func (s *Service) observeTUISummary(state *tuiSnapshotState, delta *TUISnapshotDelta, since, next uint64) {
	workers := s.snapshotWorkersLocked(true)
	delta.NoLiveWorkers = len(workers) == 0
	order := make([]string, 0, len(workers))
	for _, w := range workers {
		order = append(order, w.ID)
		row := tuiUpsert(state.workers, w.ID, w, next)
		row.value.omitCheckDetails()
		tuiUpdate(&delta.Workers, w.ID, row, since)
		for _, id := range w.RequestIDs {
			r := s.requests[id].request
			summary := tuiRequestSummary(r)
			summary.RunCostGroup = s.projectRunCostGroupLocked(w, r)
			s.showPendingOperations(summary.Approvals)
			tuiUpdate(&delta.Requests, id, tuiUpsert(state.requests, id, summary, next), since)
		}
	}
	state.order.observe(order, next)
	if state.order.version > since {
		// Copy the slice header out of the cache so the response can be encoded
		// after releasing the service lock.
		ids := state.order.value
		delta.WorkerIDs = &ids
		for id, row := range state.workers {
			if !slices.Contains(order, id) {
				delete(state.workers, id)
				delete(state.outputs, id)
				for _, requestID := range row.value.RequestIDs {
					delete(state.requests, requestID)
					delete(state.details, requestID)
					delete(state.replies, requestID)
				}
			}
		}
	}

	state.metadata.observe(s.snapshotMetadataLocked(workers), next)
	if state.metadata.version > since {
		metadata := state.metadata.value
		delta.Metadata = &metadata
	}
}

func tuiRequestSummary(r Request) Request {
	summary := Request{
		Receipt: Receipt{RequestID: r.RequestID, WorkerID: r.WorkerID},
		Status:  r.Status, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		ResultRead: r.ResultRead, RestartedAs: r.RestartedAs,
		Cost: r.Cost.clone(), CorrectionRootID: r.CorrectionRootID,
		WIPCommit: r.WIPCommit,
	}
	summary.Commits, summary.WorktreeOutcome = clonePtr(r.Commits), r.WorktreeOutcome
	if r.Check.blocksReview() {
		summary.Check = &CheckRun{Status: r.Check.Status}
	}
	if r.Status == failed {
		summary.Error, _, _ = strings.Cut(strings.TrimSpace(r.Error), "\n")
	}
	for _, approval := range r.Approvals {
		if approval.State == "pending" {
			summary.Approvals = append(summary.Approvals, approval)
		}
	}
	for _, question := range r.Questions {
		if question.State == "pending" {
			summary.Questions = append(summary.Questions, question)
		}
	}
	return summary
}

func (s *Service) observeTUIDetails(state *tuiSnapshotState, delta *TUISnapshotDelta, query TUISnapshotQuery, since, next uint64) {
	selected, ok := state.workers[query.WorkerID]
	if !ok {
		return
	}
	worker := selected.value
	ids := slices.Clone(worker.RequestIDs)
	seen := make(map[string]bool, len(ids))
	ids = append(ids, worker.ReviewOf)
	for i := 0; i < len(ids); i++ {
		id := ids[i]
		if seen[id] || state.requests[id].version == 0 {
			continue
		}
		seen[id] = true
		raw := s.requests[id].request
		request, thinking := s.snapshotRequestLocked(id)
		for i := range request.ToolGroups {
			group := &request.ToolGroups[i]
			if group.Kind == "exec" || group.Kind == "bash" {
				if diagnostic, _ := request.StepDiagnostic(*group); diagnostic.HidesInvocation() {
					group.TestDiagnostic = &diagnostic
				}
			}
			group.Output = ""
		}
		request.Reply, request.ResultRead = "", false
		detail := TUIDetails{Request: request, Thinking: thinking}
		if id == worker.LatestRequestID && raw.WorkerID == worker.ID {
			detail.CheckCommands = worker.CheckCommands
		}
		row := tuiUpsert(state.details, id, detail, next)
		if raw.WorkerID != worker.ID {
			// A conversation can reference another worker's review. It does
			// not show that worker's conversation or steps.
			row.value.Request = Request{Receipt: request.Receipt, Review: request.Review,
				ReviewHistory: request.ReviewHistory, Correction: request.Correction}
			row.value.Thinking = nil
		} else {
			tuiUpdate(&delta.Replies, id, tuiUpsert(state.replies, id, raw.Reply, next), since)
			s.observeTUIOutputs(state, delta, query, raw, next)
		}
		tuiUpdate(&delta.Details, id, row, since)
		ids = append(ids, request.CorrectionRootID)
		if request.Review != nil {
			ids = append(ids, request.Review.WriterRequestID)
		}
		if request.Correction != nil {
			for _, round := range request.Correction.Rounds {
				ids = append(ids, round.WriterRequestID)
			}
		}
	}
}

func (s *Service) observeTUIOutputs(state *tuiSnapshotState, delta *TUISnapshotDelta, query TUISnapshotQuery, request Request, next uint64) {
	if len(query.Outputs) == 0 {
		return
	}
	rows := state.outputs[query.WorkerID]
	if rows == nil {
		rows = make(map[TUIToolKey]tuiRow[string])
		state.outputs[query.WorkerID] = rows
	}
	sent := make(map[TUIToolKey]bool)
	for _, group := range request.ToolGroups {
		key := group.TUIKey(request.RequestID)
		wireKey := key
		token, requested := query.Outputs[wireKey]
		if !requested {
			// A view=1 client identifies a step by its turn and item.
			wireKey.RequestID = ""
			token, requested = query.Outputs[wireKey]
		}
		if !requested || sent[key] {
			continue
		}
		sent[key] = true
		row := rows[key]
		row.observe(group.Output, next)
		rows[key] = row
		since := state.since(token)
		if delta.Reset || row.version > since {
			delta.Outputs = append(delta.Outputs, TUIToolOutput{TUIToolKey: wireKey, Text: row.value})
		}
	}
}
