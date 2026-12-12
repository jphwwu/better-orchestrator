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

// StepFailure shows what failed and the best available reason.
type StepFailure struct {
	Command       string `json:"command"`
	ExitCode      *int   `json:"exit_code,omitempty"`
	Error         string `json:"error,omitempty"`
	Reason        string `json:"reason,omitempty"`
	LikelySandbox bool   `json:"likely_sandbox,omitempty"`
}

func newStepFailure(group ToolGroup, reason string, likelySandbox bool) StepFailure {
	failure := StepFailure{
		Command:       failureLine(cmp.Or(group.Call, group.FullCommand, group.Kind)),
		ExitCode:      group.ExitCode,
		Reason:        failureLine(reason),
		LikelySandbox: likelySandbox,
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
	return failure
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

func (r Request) stepFailureReason(group ToolGroup) (reason string, likelySandbox, failedStep bool) {
	switch {
	case group.Outcome == OutcomeFailed:
		reason, likelySandbox = failureOutput(group.Output)
		return reason, likelySandbox, true
	case group.Outcome.NotRun():
		// A refused fallback can leave the first run's failure as the tool
		// result. The legacy denied count still covers the fallback.
		if group.Status != failed || group.ItemID == "" {
			return "", false, false
		}
		for _, approval := range r.Approvals {
			if approval.ItemID == group.ItemID && approval.State == "denied" &&
				approval.Kind == runtime.HostSandboxDenialKind && len(approval.Denials) > 0 {
				if reason, likely := failureOutput(group.Output); likely {
					return reason, true, true
				}
				return approval.Denials[0], true, true
			}
		}
	case group.Kind != "exec" && group.Status == failed:
		reason, likelySandbox = failureOutput(group.Output)
		return reason, likelySandbox, true
	}
	return "", false, false
}

// Look past progress output for sandbox evidence, then prefer recognizable
// errors from stderr, recognizable errors from combined output, and plain stderr.
func failureOutput(output string) (reason string, likelySandbox bool) {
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
				return strings.TrimSuffix(denial, "]"), true
			}
			if _, problem, found := strings.Cut(line, " It could not complete the run: "); found {
				problem = strings.TrimSuffix(problem, "]")
				return problem, looksLikeSandboxFailure(problem)
			}
			if strings.Contains(line, "It ended the command at the host sandbox's timeout.") {
				return "It ended the command at the host sandbox's timeout.", false
			}
		default:
			if looksLikeSandboxFailure(line) {
				return line, true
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
	return cmp.Or(stderrDiagnostic, diagnostic, lastStderr), false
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
