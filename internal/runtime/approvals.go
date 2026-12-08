package runtime

import (
	"fmt"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// ApprovalsDisabled tells the model that a step needing an approval was
// declined because its worker was not started to ask for approvals.
const ApprovalsDisabled = "Better Orchestrator declined this operation because approvals are disabled for this worker."

// Operation describes the individual action covered by one permission callback.
type Operation struct {
	ItemID  string       `json:"item_id"`
	Kind    string       `json:"kind"`
	Command string       `json:"command,omitempty"`
	Cwd     string       `json:"cwd,omitempty"`
	Changes []FileChange `json:"changes,omitempty"`
	Purpose string       `json:"purpose"`
	Rights  string       `json:"rights"`
	// Grant is the command class the user can allow for this worker, as the
	// TUI shows it (for example "swift test *"). It is empty when the
	// operation can only be decided once.
	Grant string `json:"grant,omitempty"`
	// GrantRights says what allowing the class means in this runtime.
	GrantRights string `json:"grant_rights,omitempty"`
	// Invocation is the parsed command a grant can cover; set together with
	// Grant.
	Invocation *sandbox.Invocation `json:"-"`
	// NoGrant says why a command can only be allowed once: why no grant
	// for the worker can cover it.
	NoGrant string `json:"no_grant,omitempty"`
	// Denials are what Seatbelt denied the command in the host sandbox,
	// for an operation of kind HostSandboxDenialKind.
	Denials []string `json:"denials,omitempty"`
}

// HostSandboxDenialKind is the kind of the approval that follows a denial
// in the host sandbox (ADR 0009, point 4): it asks whether the command may
// run once more in the runtime's own profile.
const HostSandboxDenialKind = "host sandbox denial"

// HostSandboxDenial turns the review of a shell command that failed in the
// host sandbox into the fallback approval: run it once more in the
// runtime's own sandbox, described by runtimeSandbox, or give the worker
// the first result. code is the exit code the worker sees.
func HostSandboxDenial(operation Operation, runtimeSandbox string, run sandbox.CommandRun, err error, code int) Operation {
	operation.Kind = HostSandboxDenialKind
	operation.Purpose = fmt.Sprintf("It ran once in Better Orchestrator's host sandbox, without network, and failed with exit code %d. "+
		"The worker's reason: %s", code, operation.Purpose)
	operation.Rights = "Run it once more in " + runtimeSandbox + ". " +
		"It runs in the worktree as the first run left it: whatever the first run changed, scripts and tests included, " +
		"runs now with the network under the same command. Deny gives the worker the first run's result."
	operation.clearGrant()
	operation.Denials = append(operation.Denials, run.DenialLines()...)
	if run.DenialsIncomplete {
		operation.Denials = append(operation.Denials, "Seatbelt did not confirm that it reported every denial in time")
	}
	if err != nil {
		operation.Denials = append(operation.Denials, "The host sandbox could not complete the run: "+err.Error())
	}
	return operation
}

type FileChange struct {
	Path string `json:"path"`
	Kind struct {
		Type     string `json:"type"`
		MovePath string `json:"move_path,omitempty"`
	} `json:"kind"`
	Diff string `json:"diff"`
}

// HostSandboxGrantRights says what allowing a command class means for an
// OpenCode or Claude Code writing worker, whose shell commands Better
// Orchestrator first runs in the host sandbox (ADR 0009). The runtime's own
// sandbox does not block reads, the network or the iOS Simulator.
const HostSandboxGrantRights = "Matching commands of this worker in this directory run without asking until its request ends. " +
	"Commands that visibly need the network or the iOS Simulator run directly in the runtime's own sandbox; the others first run " +
	"in Better Orchestrator's host sandbox, without network, and run again in the runtime's sandbox, without asking, " +
	"only if Seatbelt denied them something there. A matching command may come joined with commands that only read in the worktree " +
	"(cd into the worktree, ls, cat, grep, tail and the like); those run with it. In the runtime's sandbox they run code this worker wrote (tests, build scripts). " +
	"That code can read your files, use the network and, through the iOS Simulator, run outside the sandbox and write anywhere. " +
	"Only allow this if you trust this worker's code like your own."

// OfferHostSandboxGrant lets the user allow the command class of
// invocation for an OpenCode or Claude Code writing worker
// (HostSandboxGrantRights). If err says why the command is not grantable,
// the review of a shell command shows that reason instead.
func (o *Operation) OfferHostSandboxGrant(invocation sandbox.Invocation, err error) {
	o.clearGrant()
	if err != nil {
		if o.Kind == "command" || o.Kind == HostSandboxDenialKind {
			o.NoGrant = err.Error()
		}
		return
	}
	o.Invocation, o.Grant = &invocation, invocation.Pattern().String()
	o.GrantRights = HostSandboxGrantRights
}

// clearGrant removes the grant offer and the reason for its absence.
func (o *Operation) clearGrant() {
	o.Invocation, o.Grant, o.GrantRights, o.NoGrant = nil, "", "", ""
}

// Decision answers one permission callback.
type Decision int

const (
	// Deny refuses the operation.
	Deny Decision = iota
	// AllowOnce allows the displayed operation once with the requested rights.
	AllowOnce
	// AllowGranted allows a command that a grant for this worker or the
	// repository's confirmed trusted commands cover. It never adds rights:
	// OpenCode and Claude Code run it in the worker's sandbox like AllowOnce;
	// Codex declines the escalation and tells the worker to run the command
	// inside its sandbox.
	AllowGranted
)

// ApprovalObserver associates permissions and execution results with one request.
type ApprovalObserver struct {
	// Denied records an operation the backend refused without asking the user.
	Denied    func(serverID string, operation Operation, reason string)
	Pending   func(serverID string, operation Operation, answer func(Decision) error)
	Resolved  func(serverID string)
	Changed   func(itemID string)
	Completed func(itemID, status string, exitCode *int)
}
