package core

import "slices"

// Outcome is what became of an exec step, as the request history shows it.
type Outcome string

const (
	// OutcomeRan is a command that ran and finished with exit code 0, or
	// without an exit code the runtime reports.
	OutcomeRan Outcome = "ran"
	// OutcomeRefusedByPolicy is a command that did not run because policy
	// refused it without asking the user.
	OutcomeRefusedByPolicy Outcome = "refused_by_policy"
	// OutcomeDeniedByUser is a command that did not run because the user
	// denied its approval.
	OutcomeDeniedByUser Outcome = "denied_by_user"
	// OutcomeFailed is a command that ran and failed, including a denial by
	// the sandbox while it ran.
	OutcomeFailed Outcome = "failed"
)

// Label is how the TUI names the outcome.
func (o Outcome) Label() string {
	switch o {
	case OutcomeRan:
		return "ran"
	case OutcomeRefusedByPolicy:
		return "refused by policy"
	case OutcomeDeniedByUser:
		return "denied by user"
	case OutcomeFailed:
		return "failed"
	default:
		return ""
	}
}

// NotRun is true for a command that did not run: policy refused it or the
// user denied it.
func (o Outcome) NotRun() bool {
	return o == OutcomeRefusedByPolicy || o == OutcomeDeniedByUser
}

const (
	declinedWithoutAsking = "The runtime declined the command without asking the user."
	declinedAfterGrant    = "A grant allowed it, but the runtime declined to run it outside its sandbox; the worker runs it again inside."
)

// resolveOutcome says what became of an exec step and, for a command that did
// not run, why. It is empty for other steps and for a step that is still
// running or was canceled. The approval of the step decides first, because
// the runtimes mark a denied command as failed or declined in different ways.
func (r Request) resolveOutcome(group ToolGroup) (Outcome, string) {
	if group.Kind != "exec" {
		return "", ""
	}
	if group.Outcome != "" {
		// A snapshot of the request has resolved it already.
		return group.Outcome, group.OutcomeReason
	}

	var approval *Approval
	for i := range r.Approvals {
		candidate := &r.Approvals[i]
		if group.ItemID == "" || candidate.ItemID != group.ItemID {
			continue
		}
		if approval == nil || candidate.State == "denied" {
			approval = candidate
		}
	}

	switch {
	case approval != nil && approval.State == "denied" && approval.Reason != "":
		return OutcomeRefusedByPolicy, approval.Reason
	case approval != nil && approval.State == "denied":
		return OutcomeDeniedByUser, ""
	case group.Refusal != "":
		return OutcomeRefusedByPolicy, group.Refusal
	}

	switch group.Status {
	case completed:
		if group.ExitCode != nil && *group.ExitCode != 0 {
			return OutcomeFailed, ""
		}
		return OutcomeRan, ""
	case failed:
		return OutcomeFailed, ""
	case "declined":
		if approval != nil && approval.State == "allowed" {
			return OutcomeRefusedByPolicy, declinedAfterGrant
		}
		return OutcomeRefusedByPolicy, declinedWithoutAsking
	default:
		return "", ""
	}
}

// outcomes copies the request's tool groups with the outcome of each exec
// step, and counts the steps that ran and failed and the commands that did
// not run, plus the denied approvals that belong to no exec step.
func (r Request) outcomes() (groups []ToolGroup, failedSteps, notRun int) {
	groups = slices.Clone(r.ToolGroups)
	for i := range groups {
		group := &groups[i]
		outcome, reason := r.resolveOutcome(*group)
		group.Outcome, group.OutcomeReason, group.Refusal = outcome, reason, ""
		switch {
		case outcome == OutcomeFailed:
			failedSteps++
		case outcome.NotRun():
			notRun++
		}
	}

	for _, approval := range r.Approvals {
		if approval.State == "denied" && !slices.ContainsFunc(groups, func(group ToolGroup) bool {
			return group.Kind == "exec" && group.ItemID != "" && group.ItemID == approval.ItemID
		}) {
			notRun++
		}
	}

	return groups, failedSteps, notRun
}

// StepCounts counts the exec steps that ran and failed, and the operations
// that did not run because policy refused them or the user denied them.
func (r Request) StepCounts() (failedSteps, denied int) {
	_, failedSteps, denied = r.outcomes()
	return failedSteps, denied
}
