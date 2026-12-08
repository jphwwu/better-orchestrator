package core

import "slices"

// What became of an exec step, as the request history shows it.
const (
	// OutcomeRan is a command that ran and finished with exit code 0, or
	// without an exit code the runtime reports.
	OutcomeRan = "ran"
	// OutcomeRefusedByPolicy is a command that did not run because policy
	// refused it without asking the user.
	OutcomeRefusedByPolicy = "refused_by_policy"
	// OutcomeDeniedByUser is a command that did not run because the user
	// denied its approval.
	OutcomeDeniedByUser = "denied_by_user"
	// OutcomeFailed is a command that ran and failed, including a denial by
	// the sandbox while it ran.
	OutcomeFailed = "failed"
)

const (
	declinedWithoutAsking = "The runtime declined the command without asking the user."
	declinedAfterGrant    = "A grant allowed it, but the runtime declined to run it outside its sandbox; the worker runs it again inside."
)

// resolveOutcome says what became of an exec step and, for a command that did
// not run, why. It is empty for other steps and for a step that is still
// running or was canceled. The approval of the step decides first, because
// the runtimes mark a denied command as failed or declined in different ways.
func (r Request) resolveOutcome(group ToolGroup) (outcome, reason string) {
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

// toolGroupsWithOutcomes copies the request's tool groups and sets the outcome
// of each exec step.
func (r Request) toolGroupsWithOutcomes() []ToolGroup {
	groups := slices.Clone(r.ToolGroups)
	for i := range groups {
		group := &groups[i]
		group.Outcome, group.OutcomeReason = r.resolveOutcome(*group)
		group.Refusal = ""
	}

	return groups
}

// FailedSteps counts the steps that ran and failed. An exec step that the
// policy refused or the user denied did not run, so it counts as denied.
func (r Request) FailedSteps() int {
	count := 0
	for _, group := range r.ToolGroups {
		if group.Kind != "exec" && group.Status == failed {
			count++
		} else if outcome, _ := r.resolveOutcome(group); outcome == OutcomeFailed {
			count++
		}
	}

	return count
}

// DeniedSteps counts the exec steps that did not run because policy refused
// them or the user denied them, and the other denied approvals.
func (r Request) DeniedSteps() int {
	count := 0
	for _, group := range r.ToolGroups {
		if outcome, _ := r.resolveOutcome(group); outcome == OutcomeRefusedByPolicy || outcome == OutcomeDeniedByUser {
			count++
		}
	}

	for _, approval := range r.Approvals {
		if approval.State != "denied" {
			continue
		}
		if !slices.ContainsFunc(r.ToolGroups, func(group ToolGroup) bool {
			return group.Kind == "exec" && group.ItemID != "" && group.ItemID == approval.ItemID
		}) {
			count++
		}
	}

	return count
}
