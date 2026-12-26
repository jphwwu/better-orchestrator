package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCheckLinesShowTheFailingCommandWithItsOutput(t *testing.T) {
	check := &core.CheckRun{Status: "failed", Commands: []core.CheckCommandResult{
		{Command: "go build ./...", DurationMS: 1200},
		{Command: "go vet ./...", ExitCode: 1, DurationMS: 300, Output: "[stderr]\nanswer.go:3: undefined: content", Denials: []string{"file-write /etc/x"}},
		{Command: "sleep 600", ExitCode: 137, TimedOut: true, DurationMS: 600000},
	}, ChangedPaths: []string{"target/"}}

	text := strings.Join(checkLines(check), "\n")
	for _, want := range []string{"Check · failed", "✓ go build ./... · exit 0", "✕ go vet ./... · exit 1", "undefined: content", "Denied · file-write /etc/x", "timed out (exit 137)", "✕ the check changed the worktree: target/"} {
		if !strings.Contains(text, want) {
			t.Errorf("check lines lack %q:\n%s", want, text)
		}
	}
	if checkLines(nil) != nil {
		t.Fatal("a request without a check shows lines")
	}
}

func TestCheckDetailStartsWithTheDiagnostic(t *testing.T) {
	lines := checkLines(&core.CheckRun{Status: "failed", Commands: []core.CheckCommandResult{{Command: "test", ExitCode: 1, Output: "[stderr]\n\nfail: expected 42\ntrace"}}})
	if len(lines) != 4 || lines[2] != "[stderr] fail: expected 42" || lines[3] != "trace" {
		t.Fatal(lines)
	}
}
