package sandbox

import (
	"errors"
	"strings"
	"testing"
)

func TestGitReportDistinguishesGitExitFromRuntimeDenial(t *testing.T) {
	for _, test := range []struct {
		result  GitRun
		err     error
		outcome string
	}{
		{GitRun{ExitCode: 0, Output: "1 file changed"}, nil, "Git exit code 0 (success)"},
		{GitRun{ExitCode: 1, Output: "nothing to commit"}, nil, "Git exit code 1 (failure)"},
		{GitRun{}, errors.New("the worktree is no longer on the assigned branch"), "without a final Git exit code"},
	} {
		report := gitRunReport("git commit -m change", test.result, test.err)
		head, body, _ := strings.Cut(report, "\n")
		if !strings.Contains(head, "Better Orchestrator") || !strings.Contains(head, test.outcome) ||
			!strings.Contains(head, "declined/error status only means the runtime did not run the command itself") {
			t.Errorf("first line for %q = %q", test.outcome, head)
		}
		if test.err == nil && (!strings.Contains(head, "ran the Git command") || !strings.Contains(body, test.result.Output)) {
			t.Errorf("missing Git result in %q", report)
		}
		if test.err != nil && (!strings.Contains(body, test.err.Error()) || !strings.Contains(body, CommitGuidance)) {
			t.Errorf("missing broker diagnostic or guidance in %q", report)
		}
	}
}

// A runtime that shows the broker's result as its own tool result gets
// Git's exit status and no talk of a declined call.
func TestGitBrokerReportCarriesGitsExitStatus(t *testing.T) {
	for _, test := range []struct {
		result GitRun
		err    error
		code   int
		text   string
	}{
		{GitRun{ExitCode: 0, Output: "1 file changed"}, nil, 0, "1 file changed"},
		{GitRun{ExitCode: 1, Output: "nothing to commit"}, nil, 1, "nothing to commit"},
		{GitRun{}, errors.New("the worktree is no longer on the assigned branch"), 1, CommitGuidance},
	} {
		report, code := GitBrokerReport("git commit -m change", test.result, test.err)
		if code != test.code || !strings.Contains(report, test.text) || !strings.Contains(report, "Better Orchestrator") {
			t.Errorf("GitBrokerReport(%+v, %v) = %q, %d", test.result, test.err, report, code)
		}
		if strings.Contains(report, "declined") {
			t.Errorf("report talks of a declined call: %q", report)
		}
	}
}
