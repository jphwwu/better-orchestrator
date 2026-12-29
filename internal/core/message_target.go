package core

import (
	"errors"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// MessageTarget is the part of a worker snapshot that determines where a
// typed message goes. A queued request can be newer than the running one.
// Progress, output, label edits and read receipts do not change the target.
type MessageTarget struct {
	WorkerID    string  `json:"worker_id"`
	OwnerID     string  `json:"owner_id"`
	Active      string  `json:"active"`
	Latest      string  `json:"latest"`
	Status      string  `json:"status"`
	Repository  string  `json:"repository"`
	Runtime     Runtime `json:"runtime"`
	Model       string  `json:"model"`
	Role        string  `json:"role"`
	ProjectOnly bool    `json:"project_only"`
	worker.StartPolicy
}

func (w Worker) MessageTarget(active string) MessageTarget {
	return MessageTarget{
		WorkerID: w.ID, OwnerID: w.OwnerID, Active: active, Latest: w.LatestRequestID,
		Status: w.Status, Repository: w.Repository, Runtime: w.Runtime.orDefault(), Model: w.Model,
		Role: w.Role, ProjectOnly: w.ProjectOnly, StartPolicy: w.StartPolicy,
	}
}

// checkMessageTargetLocked closes the race between the last TUI refresh
// and admission. In particular neither turn delivery may become a new
// request on an idle worker, or stop a successor that just started.
func (run *workerRun) checkMessageTargetLocked(input SubmitInput) error {
	if input.MessageTarget == nil {
		return nil
	}
	active := ""
	if run.active != nil && !run.active.isCanceled() {
		active = run.active.request.RequestID
	}
	if *input.MessageTarget != run.worker.MessageTarget(active) ||
		(active == "" && (input.Delivery == DeliveryNow || input.Delivery == DeliveryInterrupt)) {
		return errors.New("message target changed, check the worker and delivery again")
	}
	return nil
}
