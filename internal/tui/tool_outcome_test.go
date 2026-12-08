package tui

import (
	"testing"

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
