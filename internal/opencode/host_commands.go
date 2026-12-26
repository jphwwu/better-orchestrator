package opencode

import (
	"context"
	"fmt"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// hostOutputLimit caps the output of a command in the host sandbox. Its
// report becomes part of a prompt, so a long build log must not fill the
// model's context.
const hostOutputLimit = 64 << 10

// hostRequest is a permission request of OpenCode for a shell command that
// Better Orchestrator runs in the host sandbox instead (ADR 0009).
type hostRequest struct {
	toolID, callbackID string
	input              shellInput
	// operation is the review the user sees if the command needs the
	// fallback approval.
	operation runtime.Operation
	// answer selects allow or deny for the permission request.
	answer      func(string) error
	allow, deny string
	// readOnly marks a read-only worker's command in the dependency caches,
	// which runs in the read-only host sandbox and never asks.
	readOnly bool
}

// hostOutcome is a finished run of a hostRequest.
type hostOutcome struct {
	hostRequest
	run sandbox.CommandRun
	err error
	// reused marks the run of a shell tool call that the model already
	// got as that call's result (shell_tool.go).
	reused bool
	// finish ends the run's tracking and reports whether its outcome
	// still counts (sandbox.HostRuns.Go).
	finish func() bool
}

// hostResult is what the user sees as the result of a tool call that
// Better Orchestrator ran in the host sandbox.
type hostResult struct {
	output string
	exit   int
}

// runInHostSandbox runs a foreground shell command once in the host
// sandbox without asking, while OpenCode waits for the permission answer.
// The event loop receives the outcome (finishHostRun), so OpenCode's other
// messages keep flowing meanwhile. OpenCode withdrawing the permission
// request, the prompt's end and cancellation end the run.
func (s *Session) runInHostSandbox(ctx context.Context, turn *turnUpdates, request hostRequest) {
	if turn.hostDone == nil {
		turn.hostDone = make(chan hostOutcome)
	}
	execute := s.hostExecution(request.input, request.readOnly)
	done := turn.hostDone
	turn.hostRuns.Go(ctx, request.callbackID, func(ctx context.Context, finish func() bool) {
		run, err := execute(ctx)
		select {
		case done <- hostOutcome{hostRequest: request, run: run, err: err, finish: finish}:
		case <-ctx.Done():
		}
	})
}

// hostExecution runs a command once in the host sandbox: a writer's in its
// own, a read-only worker's dependency cache command in the read-only one.
func (s *Session) hostExecution(input shellInput, readOnly bool) func(context.Context) (sandbox.CommandRun, error) {
	if readOnly {
		return func(ctx context.Context) (sandbox.CommandRun, error) {
			return sandbox.RunDependencyCacheCommand(ctx, input.Command, input.directory(), *s.readOnlyScope)
		}
	}
	command := s.hostDirs.Command(input.Command, s.shellScope.Checkout)
	command.Dir, command.OutputLimit = input.directory(), hostOutputLimit
	command.MaskOutput = s.rememberEnvFile
	// A heavy command waits for a slot of the machine-wide limit first.
	heavy := s.HeavySlotGate
	return func(ctx context.Context) (sandbox.CommandRun, error) {
		return heavy.Run(ctx, command, sandbox.RunCommand)
	}
}

// finishHostRun answers the permission request of a finished run. A run
// without a denial that needs the user is declined, so OpenCode does not
// run the command again, and its report goes into the follow-up prompt. A
// run that failed with a denial can ask to run it again in OpenCode's
// sandbox when approvals are enabled. Otherwise the model gets the first
// result in the same way.
func (s *Session) finishHostRun(outcome hostOutcome, turn *turnUpdates) error {
	if !outcome.finish() {
		return nil
	}
	call := turn.shellCalls[outcome.toolID]
	if call.changed || call.input != outcome.input {
		// OpenCode holds a different command than the one that ran: neither
		// its result nor an approval may appear under the new input.
		turn.addToolReport(changedHostRunReport(outcome.input.Command))
		turn.denied(outcome.toolID, outcome.input.Command, denialDeclined, "OpenCode held a different command than the one that ran in the host sandbox")
		return outcome.answer(outcome.deny)
	}
	if call.closed {
		return nil
	}

	report, code := sandbox.HostReport(outcome.run, outcome.err)
	followUp := hostRunReport(outcome.input.Command, report, code)
	deliver := func() error {
		if outcome.reused {
			// The model has this result already. ACP can only decline the
			// call, which still ends the other calls of its step.
			turn.addToolReport(reusedHostRunReport(outcome.input.Command))
			turn.refuse(outcome.toolID, "declined; the earlier result of better_orchestrator_shell stands")
			turn.denied(outcome.toolID, outcome.input.Command, denialDeclined, "its earlier result from better_orchestrator_shell stands")
			return outcome.answer(outcome.deny)
		}
		turn.addHostResult(outcome.toolID, followUp, hostResult{output: report, exit: code})
		turn.denied(outcome.toolID, outcome.input.Command, denialHostSandbox,
			"it ran in the host sandbox instead of OpenCode, and its result went to the model")
		return outcome.answer(outcome.deny)
	}
	if !sandbox.HostDenied(outcome.run, outcome.err) || turn.approvals == nil || outcome.readOnly {
		return deliver()
	}

	fallback := runtime.HostSandboxDenial(outcome.operation, openCodeSandbox, outcome.run, outcome.err, code)
	fallback.OfferHostSandboxGrant(s.grantable(outcome.input))
	call.callbackID = outcome.callbackID
	turn.shellCalls[outcome.toolID] = call
	turn.approvals.Pending(outcome.callbackID, fallback, func(decision runtime.Decision) error {
		if decision == runtime.AllowOnce || decision == runtime.AllowGranted {
			return outcome.answer(outcome.allow)
		}
		return deliver()
	})
	return nil
}

// hostRunReport is the follow-up prompt's account of a command Better
// Orchestrator ran in the host sandbox instead of OpenCode, with the
// command's real exit code: OpenCode itself shows the call as declined.
func hostRunReport(command, report string, code int) string {
	outcome := "success"
	if code != 0 {
		outcome = "failure"
	}
	return fmt.Sprintf("Better Orchestrator ran the command in its host sandbox instead of OpenCode: exit code %d (%s). "+
		"OpenCode shows the call as declined only because it did not run the command itself; do not run it again for that reason.\n"+
		"Command: %q\nOutput:\n%s", code, outcome, command, report)
}

// reusedHostRunReport tells the model that the user declined running a
// command again with the network, whose result it already has.
func reusedHostRunReport(command string) string {
	return fmt.Sprintf("The user declined running the command again in OpenCode's sandbox with the network; "+
		"the earlier result of better_orchestrator_shell stands.\nCommand: %q", command)
}

// changedHostRunReport tells the model that its call changed while the
// command ran in the host sandbox, so the changed call was declined.
func changedHostRunReport(command string) string {
	return fmt.Sprintf("Better Orchestrator declined the call because OpenCode changed its input while the command ran "+
		"in the host sandbox. Only the original command ran; the changed input did not run.\nCommand: %q", command)
}

// hostOutcomes delivers finished host sandbox runs to the event loop; nil,
// which never delivers, outside a turn.
func (turn *turnUpdates) hostOutcomes() chan hostOutcome {
	if turn == nil {
		return nil
	}
	return turn.hostDone
}

// endHostRuns ends the turn's host sandbox runs and waits for them. A run
// still in progress when a prompt ends belongs to a permission request
// OpenCode no longer waits for.
func (turn *turnUpdates) endHostRuns() {
	turn.hostRuns.CancelAll()
	turn.hostRuns.Wait()
}

// addToolReport queues a result Better Orchestrator produced for the
// follow-up prompt.
func (turn *turnUpdates) addToolReport(report string) {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	turn.toolReports = append(turn.toolReports, report)
}

// addHostResult queues a host sandbox run's report for the follow-up prompt
// and keeps its result for the tool call's display.
func (turn *turnUpdates) addHostResult(toolID, report string, result hostResult) {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	turn.toolReports = append(turn.toolReports, report)
	if turn.hostResults == nil {
		turn.hostResults = make(map[string]hostResult)
	}
	turn.hostResults[toolID] = result
}

// takeToolReports returns the queued reports and empties the queue.
func (turn *turnUpdates) takeToolReports() []string {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	reports := turn.toolReports
	turn.toolReports = nil
	return reports
}

// hostResult returns the host sandbox result of a tool call, if it has one.
func (turn *turnUpdates) hostResult(toolID string) (hostResult, bool) {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	result, ok := turn.hostResults[toolID]
	return result, ok
}
