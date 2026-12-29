package core

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// TestStart describes whether the test process inside a shell step started.
type TestStart string

const (
	TestStartBlocked TestStart = "not_started"
	TestStartUnknown TestStart = "unknown"
)

const (
	queueWriteReportPrefix = "the queue's folder "
	queueWriteReportSuffix = " cannot be written here (a sandbox, for example of a Codex worker); start the step outside it"
	queueWriteReason       = "The test queue reported that its state directory was not writable."
)

// queueWriteReporter recognizes the launcher report about a failed queue write.
// The folder in the report is private and is never part of the diagnostic.
func queueWriteReporter(line string) string {
	reporter, detail, found := strings.Cut(strings.TrimSpace(line), ": "+queueWriteReportPrefix)
	if !found || !strings.HasSuffix(detail, queueWriteReportSuffix) || len(detail) <= len(queueWriteReportSuffix) {
		return ""
	}
	return reporter
}

var queueTimeLimit = regexp.MustCompile(`^[0-9]+[smh]$`)

func queuedTest(words []string) string {
	if len(words) < 6 || words[1] != "run" || !queueTimeLimit.MatchString(words[3]) {
		return ""
	}
	payload := words[4:]
	if payload[0] == "--light" {
		payload = payload[1:]
	}
	if payload[0] != "--" {
		return ""
	}
	return testCheckName(payload[1:])
}

// testStartDiagnosis uses the full invocation and a final result from the
// same exec step. Exit 125 also covers failures after launch, and a generic
// sandbox report does not say which part of the command ran.
func testStartDiagnosis(group ToolGroup, evidence SandboxEvidence) (check string, start TestStart) {
	if group.Kind != "exec" || group.Background || group.Outcome.NotRun() {
		return "", ""
	}
	noResult := group.ExitCode != nil && *group.ExitCode == 125
	if group.ExitCode != nil && !noResult && evidence != SandboxReported && evidence != SandboxSuspected && evidence != SandboxUnknown {
		return "", ""
	}
	command := group.FullCommand
	if command == "" {
		command = group.Call
	}
	commands := sandbox.LiteralCommandSequence(command)
	if len(commands) == 0 {
		return "", ""
	}
	tail := testProgramWords(commands[len(commands)-1])
	check = queuedTest(tail)
	if check == "" {
		if check = testCheckName(tail); check != "" && (noResult || evidence != SandboxSuspected) {
			return check, TestStartUnknown
		}
		return "", ""
	}
	if noResult && group.Outcome == OutcomeFailed {
		launcher := filepath.Base(tail[0])
		repeated := slices.ContainsFunc(commands[:len(commands)-1], func(words []string) bool {
			words = testProgramWords(words)
			return len(words) > 0 && filepath.Base(words[0]) == launcher
		})
		output := strings.TrimSpace(group.Output)
		lastLine := output[strings.LastIndexByte(output, '\n')+1:]
		if !repeated && queueWriteReporter(lastLine) == launcher {
			return check, TestStartBlocked
		}
	}
	return check, TestStartUnknown
}
