package core

import (
	"cmp"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

const bundleStepFailureLimit = 3

// StepFailure shows what failed and one diagnostic line from the tool result.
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
	if failure.ExitCode == nil {
		failure.Error = cmp.Or(failure.Reason, "step failed")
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

// Look past progress output for sandbox evidence and prefer stderr when the
// host runner tells us which lines came from there.
func failureOutput(output string) (reason string, likelySandbox bool) {
	var diagnostic, stderr string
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
			diagnostic = cmp.Or(diagnostic, line)
		default:
			if looksLikeSandboxFailure(line) {
				return line, true
			}
			diagnostic = cmp.Or(diagnostic, line)
			if inStderr {
				stderr = cmp.Or(stderr, line)
			}
		}
	}
	return cmp.Or(stderr, diagnostic), false
}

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
