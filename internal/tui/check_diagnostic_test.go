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
