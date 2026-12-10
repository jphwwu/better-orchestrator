package core

import (
	"context"
	"errors"
	"strings"
	"time"
)

// CancelSource says who stopped a request. The service derives it from the
// connection a cancel arrives on (the TUI socket or the coordinator socket
// with its owner header) or from its own caller, never from a field the
// client sends, so older clients are covered too.
type CancelSource struct {
	// Source is tui, coordinator, service, or unknown for a request
	// recorded before the service kept the source.
	Source string `json:"source"`
	// Action is cancel or close: a close stops the worker's work too.
	Action string `json:"action,omitempty"`
	// OwnerID and OwnerLabel name the coordinating agent's conversation.
	// Only the state file and the TUI carry the owner ID.
	OwnerID    string `json:"owner_id,omitempty"`
	OwnerLabel string `json:"owner_label,omitempty"`
	// Reason says why the service stopped the request on its own.
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

const (
	CancelFromTUI         = "tui"
	CancelFromCoordinator = "coordinator"
	CancelFromService     = "service"
	CancelSourceUnknown   = "unknown"
)

const (
	cancelAction = "cancel"
	closeAction  = "close"
)

// ErrWorkerCancelRefused marks a cancel that a coordinating agent may not
// make. Its message names the reason.
var ErrWorkerCancelRefused = errors.New("worker cancel refused")

// recordCancel keeps the first source that stopped the request.
func (r *requestRun) recordCancel(source CancelSource) {
	if r.request.CanceledBy != nil {
		return
	}
	source.At = time.Now()
	r.request.CanceledBy = &source
}

// recordServiceCancel names the service as the source of a request that
// ended canceled without a cancel from the user or a coordinating agent,
// such as a reviewer of a stopped correction loop or one that timed out.
func (r *requestRun) recordServiceCancel() {
	reason := ""
	if errors.Is(r.cancelContext.Err(), context.DeadlineExceeded) {
		reason = "review timeout"
	}
	r.recordCancel(CancelSource{Source: CancelFromService, Reason: reason})
}

// cancelSource returns the recorded source of a canceled request, unknown
// for one recorded before the service kept it, and nil for any other.
func (r Request) cancelSource() *CancelSource {
	if r.CanceledBy != nil {
		source := *r.CanceledBy
		return &source
	}
	if r.Status == canceled {
		return &CancelSource{Source: CancelSourceUnknown}
	}
	return nil
}

// Incomplete reports that the request stopped before its runtime finished
// it: its reply, if any, is partial.
func (r Request) Incomplete() bool {
	return r.Status == canceled || r.Status == interrupted
}

// CancelSummary describes who canceled the request, or "" when nobody did.
func (r Request) CancelSummary() string {
	source := r.cancelSource()
	if source == nil {
		return ""
	}

	if source.Action == interruptAction {
		return r.interruptSummary(source)
	}

	switch source.Source {
	case CancelFromTUI:
		if source.Action == closeAction {
			return "canceled in the TUI by closing the worker"
		}
		return "canceled in the TUI"
	case CancelFromCoordinator:
		summary := "canceled by the coordinating agent"
		if source.OwnerLabel != "" {
			summary += " " + source.OwnerLabel
		}
		if source.Action == closeAction {
			summary += " by closing the worker"
		}
		return summary
	case CancelFromService:
		if source.Reason != "" {
			return "canceled by the service: " + source.Reason
		}
		return "canceled by the service"
	default:
		return "canceled by an unknown source"
	}
}

// interruptSummary describes a request that a message with delivery interrupt
// stopped: who sent the message, and which request it started.
func (r Request) interruptSummary(source *CancelSource) string {
	summary := "interrupted by a new message"
	switch source.Source {
	case CancelFromTUI:
		summary += " from the TUI"
	case CancelFromCoordinator:
		summary += " from the coordinating agent"
		if source.OwnerLabel != "" {
			summary += " " + source.OwnerLabel
		}
	}
	if r.InterruptedBy != "" {
		summary += " (request " + r.InterruptedBy + ")"
	}
	return summary
}

// WIPSummary names the WIP commit that saved the partial changes of a canceled
// writer, or says why there is none, or returns "" when the cancel made no
// WIP commit. A commit with a message is one the Git broker could not
// record, so the reset that would dissolve it is not offered.
func (r Request) WIPSummary() string {
	switch {
	case r.WIPCommit != "" && r.WIPMessage != "":
		return "WIP commit " + shortCommit(r.WIPCommit) + " saved the partial changes, but " + strings.Join(strings.Fields(r.WIPMessage), " ")
	case r.WIPCommit != "":
		return "WIP commit " + shortCommit(r.WIPCommit) + " saved the partial changes; git reset --soft HEAD~1 in the worktree drops it and keeps them"
	case r.WIPMessage != "":
		return strings.Join(strings.Fields(r.WIPMessage), " ")
	}
	return ""
}

func shortCommit(commit string) string {
	return commit[:min(len(commit), 12)]
}

// cancelUnlaunchedReviewers cancels the reviewers prepared for a writer's
// request that ended without completing, and records why.
func cancelUnlaunchedReviewers(reviewers []*workerRun, writerStatus string) {
	for _, reviewer := range reviewers {
		reviewer.active.recordCancel(CancelSource{Source: CancelFromService, Reason: "writer " + writerStatus})
		reviewer.active.cancel()
	}
}

// coordinatorRefusalLocked returns why the conversation ownerID may not act
// on the worker, or "". verb names the action in the message.
func coordinatorRefusalLocked(run *workerRun, ownerID, verb string) string {
	switch {
	case run.worker.OwnerID == "":
		return "worker has no owning conversation"
	case ownerID == "":
		return verb + " requires a conversation identity"
	case run.worker.OwnerID != ownerID:
		return "worker belongs to another conversation"
	}
	return ""
}

// closeCancelSource is the source of the work a close stops. A coordinating
// agent closes only a worker of its own conversation, so the worker's owner
// label names that conversation.
func closeCancelSource(run *workerRun, by closer) CancelSource {
	switch by.actor {
	case User:
		return CancelSource{Source: CancelFromTUI, Action: closeAction}
	case Coordinator:
		return CancelSource{Source: CancelFromCoordinator, Action: closeAction, OwnerID: by.ownerID, OwnerLabel: run.worker.OwnerLabel}
	default:
		return CancelSource{Source: CancelFromService, Action: closeAction, Reason: by.reason}
	}
}
