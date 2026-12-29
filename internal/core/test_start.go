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

func queuePayload(words []string) []string {
	if len(words) < 6 || words[1] != "run" || !queueTimeLimit.MatchString(words[3]) {
		return nil
	}
	payload := words[4:]
	if payload[0] == "--light" {
		payload = payload[1:]
	}
	if payload[0] != "--" {
		return nil
	}
	return payload[1:]
}

// onlyReportLine accepts one diagnostic with optional stream labels.
func onlyReportLine(output string) string {
	var report string
	for line := range strings.SplitSeq(output, "\n") {
		switch line = strings.TrimSpace(line); line {
		case "", "[stdout]", "[stderr]":
			continue
		}
		if report != "" {
			return ""
		}
		report = line
	}
	return report
}

func genericTestDenial(report string) bool {
	if strings.HasPrefix(strings.ToLower(report), "seatbelt denied:") {
		return true
	}
	switch strings.ToLower(strings.TrimSuffix(report, ".")) {
	case "command denied by sandbox", "operation not permitted", "permission denied", "read-only file system":
		return true
	}
	return false
}

// A test-case report establishes more than a generic permission message in
// the same output. A package summary alone can describe a build failure.
var failedTestCase = regexp.MustCompile(`^(?:---[ \t]+FAIL: |FAIL: (?:Test|test)[[:word:]]|FAILED[ \t]+\S+::|Test Case '.+' failed[ .(])`)

func failedTestCaseReport(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		if line = strings.TrimSpace(line); failedTestCase.MatchString(line) {
			return line
		}
	}
	return ""
}

// describeTestStart uses the full shell invocation and the result of that
// same step. An ambiguous shell expression or output cannot prove a launch.
func describeTestStart(group ToolGroup, failure *StepFailure) {
	if group.Background || group.Outcome.NotRun() {
		return
	}
	noResult := group.ExitCode != nil && *group.ExitCode == 125
	evidence := failure.SandboxEvidence
	if group.ExitCode != nil && !noResult && evidence == SandboxNone {
		return
	}
	command := group.shellCommand()
	commands := sandbox.LiteralCommandSequence(command)
	if len(commands) == 0 {
		if noResult && identifyTestCommand(command).identified {
			failure.TestStart, failure.TestCheck = TestStartUnknown, "test invocation"
		}
		return
	}
	tail := testProgramWords(commands[len(commands)-1])
	report := onlyReportLine(group.Output)
	if check := testCheckName(envCommandWords(queuePayload(tail))); check != "" {
		failure.TestStart, failure.TestCheck = TestStartUnknown, check
		launcher := filepath.Base(tail[0])
		if noResult && group.shellFailed() && queueWriteReporter(report) == launcher &&
			quietQueuePrefix(commands[:len(commands)-1], launcher) {
			failure.TestStart = TestStartBlocked
		}
		return
	}
	check := testCheckName(tail)
	if check == "" {
		return
	}
	if group.shellFailed() && len(commands) == 1 {
		if result := failedTestCaseReport(group.Output); result != "" {
			if evidence != SandboxReported || genericTestDenial(failure.Reason) {
				failure.SandboxEvidence, failure.LikelySandbox = SandboxNone, false
				failure.NextCheck = SandboxNone.nextCheck()
			}
			failure.Reason = failureLine(result)
			if noResult {
				failure.TestCheck = check
				failure.Reason = "A test case reported a failure."
			}
			return
		}
	}
	if noResult || group.ExitCode == nil || evidence == SandboxUnknown || evidence == SandboxReported || genericTestDenial(report) {
		failure.TestStart, failure.TestCheck = TestStartUnknown, check
	}
}

// A preceding command that can print arbitrary output prevents attributing
// the sole report to the last command. Recognize the quiet file edits a
// writer commonly puts before the queue invocation.
func quietQueuePrefix(commands [][]string, launcher string) bool {
	for _, words := range commands {
		if len(words) < 3 || filepath.Base(words[0]) == launcher {
			return false
		}
		switch filepath.Base(words[0]) {
		case "cp":
			words = words[1:]
		case "gofmt":
			if words[1] != "-w" {
				return false
			}
			words = words[2:]
		default:
			return false
		}
		if slices.ContainsFunc(words, func(word string) bool { return strings.HasPrefix(word, "-") }) {
			return false
		}
	}
	return true
}
