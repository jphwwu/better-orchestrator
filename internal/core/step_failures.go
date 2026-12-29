package core

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

const bundleStepFailureLimit = 3

// SandboxEvidence describes what the service can establish about a restriction.
// The empty value means the service did not supply a classification.
type SandboxEvidence string

const (
	SandboxConfirmed SandboxEvidence = "confirmed"
	SandboxReported  SandboxEvidence = "reported_unconfirmed"
	SandboxSuspected SandboxEvidence = "suspected"
	SandboxNone      SandboxEvidence = "no_evidence"
	SandboxUnknown   SandboxEvidence = "unknown"
)

func (e SandboxEvidence) Label() string {
	switch e {
	case SandboxConfirmed:
		return "Policy denial confirmed"
	case SandboxReported:
		return "Sandbox denial reported, unconfirmed"
	case SandboxSuspected:
		return "Sandbox restriction suspected"
	case SandboxNone:
		return "No sandbox evidence"
	default:
		return "Sandbox evidence unknown"
	}
}

func (e SandboxEvidence) nextCheck() string {
	switch e {
	case SandboxConfirmed:
		return "Review the recorded policy reason and choose an operation it permits."
	case SandboxReported, SandboxSuspected:
		return "Check the working directory, inputs, and runtime diagnostics with current permissions."
	case SandboxUnknown:
		return "Inspect the request status and available output before retrying with current permissions."
	default:
		return "Check the command output, working directory, and inputs with current permissions."
	}
}

// StepFailure shows what failed and the best available reason.
type StepFailure struct {
	Command         string          `json:"command"`
	ExitCode        *int            `json:"exit_code,omitempty"`
	Error           string          `json:"error,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	LikelySandbox   bool            `json:"likely_sandbox,omitempty"`
	SandboxEvidence SandboxEvidence `json:"sandbox_evidence,omitempty"`
	NextCheck       string          `json:"next_check,omitempty"`
	TestStart       TestStart       `json:"test_start,omitempty"`
	TestCheck       string          `json:"test_check,omitempty"`
}

// HidesInvocation reports when a diagnostic uses a safe label instead of
// the recorded command and output.
func (failure StepFailure) HidesInvocation() bool {
	return failure.TestCheck != "" || failure.Reason == queueWriteReason
}

// StepDiagnostic returns a diagnostic for a failed, explicitly refused or
// unfinished command, or a failed tool. counted says whether it contributes
// to the legacy ordinary_failed_steps or sandbox_failures count.
func (r Request) StepDiagnostic(group ToolGroup) (diagnostic StepFailure, counted bool) {
	group.Outcome, group.OutcomeReason = r.resolveOutcome(group)
	if group.TestDiagnostic != nil {
		return *group.TestDiagnostic, group.shellFailed()
	}
	reason, evidence, counted := r.stepFailureEvidence(group)
	if evidence == "" {
		return StepFailure{}, false
	}
	failure := StepFailure{
		Command:         failureLine(cmp.Or(group.Call, group.FullCommand, group.Kind)),
		ExitCode:        group.ExitCode,
		Reason:          failureLine(reason),
		LikelySandbox:   counted && evidence != SandboxNone,
		SandboxEvidence: evidence,
		NextCheck:       evidence.nextCheck(),
	}
	describeTestStart(group, &failure)
	if failure.HidesInvocation() {
		failure.Command = cmp.Or(failure.TestCheck, "queue invocation")
	}
	switch failure.TestStart {
	case TestStartBlocked:
		failure.Reason = failure.TestCheck + " did not start. " + queueWriteReason
		failure.SandboxEvidence = SandboxReported
		failure.LikelySandbox = counted
		failure.NextCheck = "Review the invocation and checkout, then run the test via the approved host queue."
	case TestStartUnknown:
		failure.Reason = "Whether " + failure.TestCheck + " started is unknown."
		failure.NextCheck = "Review the recorded step locally for evidence of test start before retrying."
	}
	if failure.Reason == "" && group.ExitCode == nil && group.Kind != "exec" {
		failure.Reason = failureLine(group.Output)
	}
	if failure.Reason == "" {
		failure.Reason = "no error message recognized"
		if failure.ExitCode != nil {
			failure.Reason += fmt.Sprintf(" (exit code %d)", *failure.ExitCode)
		}
	}
	if failure.ExitCode == nil {
		failure.Error = failure.Reason
	}
	return failure, counted
}

func failureLine(line string) string {
	line = oneLine(line, 160)
	const maxJSONBytes = 256
	prefix, _ := diagnosticPrefix(line, maxJSONBytes-len("..."))
	if prefix != line {
		return prefix + "..."
	}
	return line
}

func (r Request) stepFailureEvidence(group ToolGroup) (reason string, evidence SandboxEvidence, counted bool) {
	switch {
	case group.shellFailed(), group.Kind != "exec" && group.Status == failed:
		reason, evidence = failureOutput(group.Output)
		return reason, evidence, true
	case group.Outcome.NotRun():
		// A refused fallback can leave the first run's failure as the tool
		// result. The legacy denied count still covers the fallback.
		if group.Status == failed && group.ItemID != "" {
			for _, approval := range r.Approvals {
				if approval.ItemID == group.ItemID && approval.State == "denied" &&
					approval.Kind == runtime.HostSandboxDenialKind && len(approval.Denials) > 0 {
					// Legacy host fallback records mix kernel denials with
					// runner errors and incomplete-log notes.
					if reason, evidence := failureOutput(group.Output); evidence != SandboxNone {
						return reason, evidence, true
					}
					return approval.Denials[0], SandboxSuspected, true
				}
			}
		}
		if group.Outcome == OutcomeRefusedByPolicy {
			switch group.OutcomeReason {
			case declinedAfterGrant:
				// The decline reroutes the command to the existing sandbox.
			case "", declinedWithoutAsking:
				reason, evidence := failureOutput(group.Output)
				if evidence == SandboxNone {
					evidence = SandboxUnknown
				}
				return cmp.Or(reason, group.OutcomeReason, "No policy reason was recorded."), evidence, false
			default:
				return group.OutcomeReason, SandboxConfirmed, false
			}
		}
	case (group.Kind == "exec" || group.Kind == "bash") && RequestFinished(r.Status) &&
		(group.Status == toolRunning || group.Status == canceled || group.Status == interrupted):
		return "No final command result was reported.", SandboxUnknown, false
	}
	return "", "", false
}

// Look past progress output for sandbox reports or symptoms, then prefer
// recognizable errors from stderr, combined output, and plain stderr.
func failureOutput(output string) (string, SandboxEvidence) {
	var diagnostic, stderrDiagnostic, lastStderr string
	inStderr := false
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			continue
		case line == "[stderr]":
			inStderr = true
		case strings.HasPrefix(line, "[Better Orchestrator ran this command in"):
			if _, denial, found := strings.Cut(line, "Seatbelt denied: "); found {
				return strings.TrimSuffix(denial, "]"), SandboxReported
			}
			if _, problem, found := strings.Cut(line, " It could not complete the run: "); found {
				problem = strings.TrimSuffix(problem, "]")
				if looksLikeSandboxFailure(problem) {
					return problem, SandboxSuspected
				}
				return problem, SandboxNone
			}
			if strings.Contains(line, "It ended the command at the host sandbox's timeout.") {
				return "It ended the command at the host sandbox's timeout.", SandboxNone
			}
		default:
			if queueWriteReporter(line) != "" {
				return queueWriteReason, SandboxReported
			}
			if strings.EqualFold(line, "Command denied by sandbox") {
				return line, SandboxReported
			}
			if looksLikeSandboxFailure(line) {
				return line, SandboxSuspected
			}
			if inStderr {
				lastStderr = line
				if stderrDiagnostic == "" && errorLine.MatchString(line) {
					stderrDiagnostic = line
				}
			} else if diagnostic == "" && errorLine.MatchString(line) {
				diagnostic = line
			}
		}
	}
	return cmp.Or(stderrDiagnostic, diagnostic, lastStderr), SandboxNone
}

// IsDiagnosticLine recognizes errors in retained tool and check output.
// It makes no claim about the cause of an error.
func IsDiagnosticLine(line string) bool {
	return errorLine.MatchString(line) || looksLikeSandboxFailure(line)
}

// Match the positions and separators that tools use for diagnostics.
var errorLine = regexp.MustCompile(
	`(?i:(?:^(?:::)?|: |[0-9]:)(?:fatal(?: error)?|error|panic)(?:\[[^\]]+\]|[ \t]+TS[0-9]+)?:)` +
		`|(?i:^(?:fatal|error|panic)(?:[ \t]|$))` +
		`|^(?:---[ \t]+)?FAIL(?:ED)?(?:[: \t]|$)` +
		`|^npm ERR!(?:[ \t]|$)` +
		`|(?i:(?:^(?:::)?|: |[0-9]:)(?:no such file or directory|command not found|assertion failed)(?:[: .]|$))` +
		`|^(?:[[:word:]]+\.)*(?:[A-Z][[:word:]]*(?:Error|Exception)|Error|Exception|KeyboardInterrupt|SystemExit)(?::|$)` +
		`|^.+\.go:[0-9]+:[0-9]+: ?(?:undefined:|cannot |syntax error:)`)

func looksLikeSandboxFailure(line string) bool {
	lower := strings.ToLower(line)
	return slices.ContainsFunc([]string{
		"seatbelt denied", "denied by sandbox", "denied by the sandbox", "sandbox denied", "sandbox(denied)",
		"operation not permitted", "permission denied", "read-only file system",
		"could not resolve host", "could not resolve proxy", "temporary failure in name resolution",
		"enotfound", "getaddrinfo", "name or service not known", "nodename nor servname provided",
		"failed to establish a new connection", "network is unreachable", "network access is disabled", "error connecting to api.github.com", "curl: (7)",
	}, func(fragment string) bool {
		return strings.Contains(lower, fragment)
	}) || (strings.Contains(lower, "lookup ") && strings.Contains(lower, "no such host"))
}
