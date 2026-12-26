package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestEachExecStepShowsWhatBecameOfIt(t *testing.T) {
	m := testModel(120, 30)
	request := m.data.Requests["r1"]
	request.Status = "working"
	request.ToolGroups = []core.ToolGroup{
		{TurnID: "t", ItemID: "a", Kind: "exec", Call: "make build", Status: "completed", Outcome: core.OutcomeRan},
		{TurnID: "t", ItemID: "b", Kind: "exec", Call: "curl example.test", Status: "failed",
			Outcome: core.OutcomeRefusedByPolicy, OutcomeReason: "network access is not allowed"},
		{TurnID: "t", ItemID: "c", Kind: "exec", Call: "rm -rf build", Status: "declined", Outcome: core.OutcomeDeniedByUser},
		{TurnID: "t", ItemID: "d", Kind: "exec", Call: "make lint", Status: "failed", Outcome: core.OutcomeFailed},
	}
	m.data.Requests["r1"] = request

	for _, want := range []string{"● ran", "✕ refused by policy", "✕ denied by user", "✕ failed"} {
		find(t, m, want)
	}

	x, y := find(t, m, "exec curl example.test")
	m = click(m, x, y)
	find(t, m, "Result refused by policy: network access is not allowed")
}

func TestExpandedSearchShowsSandboxEvidenceAndSafeNextCheck(t *testing.T) {
	one, two := 1, 2
	for _, sample := range []struct {
		name, status, output, refusal string
		exitCode                      *int
		evidence, result, guidance    string
	}{
		{name: "reported", status: "failed", output: "Command denied by sandbox",
			evidence: "Sandbox denial reported, unconfirmed · exit code unknown", result: "Result failed",
			guidance: "Check the working directory, inputs, and runtime diagnostics with current permissions."},
		{name: "suspected", status: "failed", output: "rg: private: Permission denied", exitCode: &two,
			evidence: "Sandbox restriction suspected", result: "Result failed (exit 2)",
			guidance: "Check the working directory, inputs, and runtime diagnostics with current permissions."},
		{name: "confirmed", status: "declined", refusal: "The branch policy refused the requested switch.",
			evidence: "Policy denial confirmed · exit code unknown", result: "Result refused by policy",
			guidance: "Review the recorded policy reason and choose an operation it permits."},
		{name: "no hits", status: "failed", exitCode: &one,
			evidence: "No sandbox evidence", result: "Result failed (exit 1)",
			guidance: "Check the command output, working directory, and inputs with current permissions."},
		{name: "interrupted", status: "interrupted",
			evidence: "Sandbox evidence unknown · exit code unknown", result: "Result interrupted",
			guidance: "Inspect the request status and available output before retrying with current permissions."},
	} {
		t.Run(sample.name, func(t *testing.T) {
			m := testModel(120, 30)
			group := core.ToolGroup{Kind: "exec", Call: "rg needle .", ItemID: "search",
				Status: sample.status, Output: sample.output, ExitCode: sample.exitCode}
			if sample.refusal != "" {
				group.Outcome, group.OutcomeReason = core.OutcomeRefusedByPolicy, sample.refusal
			}
			request := core.Request{Status: "failed", ToolGroups: []core.ToolGroup{group}}
			key := groupKey("w1", "r1", group)
			m.expandedGroups[key] = true
			text := ansi.Strip(strings.Join(m.groupLines(key, request, group, 120), "\n"))
			for _, want := range []string{sample.evidence, sample.result, sample.guidance, sample.output, sample.refusal} {
				if !strings.Contains(text, want) {
					t.Errorf("expanded step lacks %q:\n%s", want, text)
				}
			}
		})
	}
}
