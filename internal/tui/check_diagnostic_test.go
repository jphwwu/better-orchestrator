package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCheckDetailLeadsWithTheDiagnosticOrReason(t *testing.T) {
	failed := &core.CheckRun{Status: "failed", Commands: []core.CheckCommandResult{{
		Command: "fixture-check", ExitCode: 1,
		Output: "Preparing sources\nCompiling fixtures\n[stderr]\n \t\nfixture.go:3: undefined: value\nmore detail",
	}}}
	lines := checkLines(failed)
	if len(lines) < 3 || lines[2] != "[stderr] fixture.go:3: undefined: value" || !strings.Contains(strings.Join(lines, "\n"), "Preparing sources") {
		t.Fatalf("check detail = %q", lines)
	}
	for _, status := range []string{"skipped", "error"} {
		const reason = "The checkout is unavailable."
		lines = checkLines(&core.CheckRun{Status: status, Error: reason})
		if len(lines) != 2 || lines[0] != "Check · "+status || lines[1] != reason {
			t.Fatalf("check detail = %q with status %q", lines, status)
		}
	}
}

func TestCheckDetailFindsDiagnosticsPastProgress(t *testing.T) {
	for _, tc := range []struct {
		output, first string
	}{
		{"Preparing\nFAIL: TestBuild\n[stderr]\ncleanup", "FAIL: TestBuild"},
		{"[stderr]\nstarting\nerror: bad config", "[stderr] error: bad config"},
		{"[stdout]\ncompiling\nFAIL: TestBuild\n[stderr]\ncleanup", "[stdout] FAIL: TestBuild"},
		{"[stdout]\ncompile\n[stderr]\nlinking\nfixture.go:3:9: undefined: value", "[stderr] fixture.go:3:9: undefined: value"},
	} {
		lines := checkOutputLines(tc.output)
		if len(lines) == 0 || lines[0] != tc.first {
			t.Errorf("want %q first, got %q", tc.first, lines)
		}
		for _, line := range strings.Split(tc.output, "\n") {
			if !strings.Contains(strings.Join(lines, "\n"), line) {
				t.Errorf("lost %q in %q", line, lines)
			}
		}
	}
}
