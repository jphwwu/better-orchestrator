package core

import (
	"encoding/json"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// TestRequestHistoryShowsWhatBecameOfEachExecStep drives the four cases through
// the service with the events each runtime produces for them: Codex reports a
// refused or denied command as declined, OpenCode and Claude Code as failed,
// and only a refusal without an approval carries the runtime's own reason.
func TestRequestHistoryShowsWhatBecameOfEachExecStep(t *testing.T) {
	t.Parallel()
	zero, one := 0, 1
	const policy = "network access is not allowed"
	for _, test := range []struct {
		name                       string
		refusedStatus, failedState string
		// refusalByRuntime says whether the runtime reports a refusal that has no approval.
		refusalByRuntime bool
		exit             *int
	}{
		{name: "codex", refusedStatus: "declined", failedState: "failed", exit: &one},
		{name: "opencode", refusedStatus: "failed", failedState: "failed", refusalByRuntime: true, exit: &one},
		{name: "claude code", refusedStatus: "failed", failedState: "failed", refusalByRuntime: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, _ := startChangesFixture(t)
			exec := func(id, status string, exit *int, refusal string) {
				f.req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: id, Kind: "exec", Call: id, Status: status, ExitCode: exit, Refusal: refusal})
			}

			exec("ran", "running", nil, "")
			exec("ran", "completed", &zero, "")

			f.req.Approvals.Denied("", runtime.Operation{ItemID: "policy", Kind: "command", Command: "curl x"}, policy)
			exec("policy", test.refusedStatus, nil, "")

			f.req.Approvals.Pending("server-1", runtime.Operation{ItemID: "user", Kind: "command", Command: "rm x"}, func(runtime.Decision) error { return nil })
			status, err := f.service.Status(f.receipt.RequestID)
			if err != nil || len(status.Approvals) != 2 {
				t.Fatalf("approvals: %+v, %v", status.Approvals, err)
			}
			if err := f.service.DecideApproval(status.Approvals[1].ID, DecisionDeny); err != nil {
				t.Fatal(err)
			}
			exec("user", test.refusedStatus, nil, "")

			exec("failed", test.failedState, test.exit, "")

			if test.refusalByRuntime {
				exec("no approval", test.refusedStatus, nil, runtime.ApprovalsDisabled)
			}

			want := map[string][2]string{
				"ran":    {string(OutcomeRan), ""},
				"policy": {string(OutcomeRefusedByPolicy), policy},
				"user":   {string(OutcomeDeniedByUser), ""},
				"failed": {string(OutcomeFailed), ""},
			}
			denied := 2
			if test.refusalByRuntime {
				want["no approval"] = [2]string{string(OutcomeRefusedByPolicy), runtime.ApprovalsDisabled}
				denied++
			}

			status, err = f.service.Status(f.receipt.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			result := status.CoordinatorResult(true)
			if len(result.ToolGroups) != len(want) {
				t.Fatalf("tool groups: %+v", result.ToolGroups)
			}
			for _, group := range result.ToolGroups {
				if got := [2]string{string(group.Outcome), group.OutcomeReason}; got != want[group.ItemID] {
					t.Errorf("%s: outcome %q, want %q", group.ItemID, got, want[group.ItemID])
				}
				if group.Refusal != "" {
					t.Errorf("%s: the raw refusal leaks into the history: %q", group.ItemID, group.Refusal)
				}
			}
			if summary := result.StepSummary; summary.Failed != 1 || summary.Denied != denied || summary.Steps != len(want) {
				t.Errorf("step summary: %+v, want 1 failed and %d denied of %d steps", summary, denied, len(want))
			}

			if compact := status.CoordinatorResult(false); compact.StepSummary.Denied != denied || len(compact.ToolGroups) != 0 {
				t.Errorf("compact result: %+v", compact.StepSummary)
			}
			finishChangesFixture(t, f)
		})
	}
}

func TestOutcomeOfStepsWithoutApprovals(t *testing.T) {
	t.Parallel()
	one := 1
	request := Request{Approvals: []Approval{{Operation: runtime.Operation{ItemID: "granted"}, State: "allowed", Reason: "Allowed for this worker"}}}
	for _, test := range []struct {
		name  string
		group ToolGroup
		want  Outcome
	}{
		{"running", ToolGroup{Kind: "exec", Status: "running"}, ""},
		{"canceled", ToolGroup{Kind: "exec", Status: "canceled"}, ""},
		{"completed", ToolGroup{Kind: "exec", Status: "completed"}, OutcomeRan},
		{"completed with a failing exit code", ToolGroup{Kind: "exec", Status: "completed", ExitCode: &one}, OutcomeFailed},
		{"declined", ToolGroup{Kind: "exec", Status: "declined"}, OutcomeRefusedByPolicy},
		{"declined after a grant", ToolGroup{Kind: "exec", ItemID: "granted", Status: "declined"}, OutcomeRefusedByPolicy},
		{"not an exec step", ToolGroup{Kind: "tool", Status: "failed"}, ""},
	} {
		if got, _ := request.resolveOutcome(test.group); got != test.want {
			t.Errorf("%s: outcome %q, want %q", test.name, got, test.want)
		}
	}
}

// An older client that does not know the denied count still decodes the summary.
func TestStepSummaryWithDeniedDecodesInAnOlderClient(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(StepSummary{Steps: 3, Failed: 1, Denied: 2})
	if err != nil {
		t.Fatal(err)
	}

	var older struct {
		Steps  int `json:"steps"`
		Failed int `json:"failed_steps"`
	}
	if err := json.Unmarshal(data, &older); err != nil || older.Steps != 3 || older.Failed != 1 {
		t.Fatalf("older client decoded %+v from %s: %v", older, data, err)
	}

	var current StepSummary
	if err := json.Unmarshal([]byte(`{"steps":3,"failed_steps":1}`), &current); err != nil || current.Denied != 0 {
		t.Fatalf("a summary without denied decoded as %+v: %v", current, err)
	}
}
