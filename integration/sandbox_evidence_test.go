package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	sandboxEvidenceTask           = "Compare search failures."
	sandboxEvidenceDisconnectTask = "Disconnect during a search."
)

func TestCodexSandboxEvidenceInCoordinatorStatusAndDelivery(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	commitInitialFile(h)
	const run = "search"
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--run", run, "--task", sandboxEvidenceTask)
	var status core.CoordinatorRequest
	pollUntil(t, func() bool {
		status = cliJSON[core.CoordinatorRequest](h, "status", receipt.RequestID)
		return core.RequestFinished(status.Status)
	})
	summary := status.StepSummary
	if status.Status != "completed" || status.AckID != "" || summary.Failed != 4 || summary.OrdinaryFailures != 2 ||
		summary.SandboxFailures != 2 || summary.Denied != 1 || len(summary.Failures) != 5 || summary.FailuresOmitted != 0 {
		t.Fatalf("status = %+v", status)
	}
	one, two := 1, 2
	for i, want := range []struct {
		evidence core.SandboxEvidence
		reason   string
		exitCode *int
		likely   bool
	}{
		{core.SandboxReported, "Command denied by sandbox", nil, true},
		{core.SandboxConfirmed, "the coordinating agent handles branches.", nil, false},
		{core.SandboxSuspected, "rg: private: Permission denied", &two, true},
		{core.SandboxNone, "no error message recognized (exit code 1)", &one, false},
		{core.SandboxNone, "rg: missing: No such file or directory", &two, false},
	} {
		got := summary.Failures[i]
		if got.SandboxEvidence != want.evidence || !strings.Contains(got.Reason, want.reason) ||
			!reflect.DeepEqual(got.ExitCode, want.exitCode) || got.LikelySandbox != want.likely || got.NextCheck == "" {
			t.Errorf("failure %d = %+v, want evidence %q, reason %q, exit code %v and guidance",
				i, got, want.evidence, want.reason, want.exitCode)
		}
	}

	session := connectMCP(h)
	args := map[string]any{"request_id": receipt.RequestID}
	mcpStatus := mcpJSON[core.CoordinatorRequest](h, session, "request_status", args)
	if mcpStatus.AckID != "" {
		t.Errorf("MCP inspection issued a delivery acknowledgment: %q", mcpStatus.AckID)
	}
	for name, observed := range map[string]core.CoordinatorRequest{
		"MCP status": mcpStatus,
		"CLI wait":   cliJSON[core.CoordinatorRequest](h, "wait", receipt.RequestID),
		"MCP wait":   mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", args),
	} {
		if !reflect.DeepEqual(observed.StepSummary, summary) {
			t.Errorf("%s summary = %+v, want %+v", name, observed.StepSummary, summary)
		}
	}

	input := map[string]any{"run_label": run, "until_quiescent": true, "debounce_seconds": 0}
	bundle := mcpJSON[core.RunBundle](h, session, "wait_for_run", input)
	replay := mcpJSON[core.RunBundle](h, session, "wait_for_run", input)
	if bundle.BundleID == "" || bundle.Repeat || !replay.Repeat || replay.BundleID != bundle.BundleID ||
		len(bundle.Entries) != 1 || len(replay.Entries) != 1 ||
		bundle.Entries[0].RequestID != receipt.RequestID || replay.Entries[0].RequestID != receipt.RequestID {
		t.Fatalf("delivery and replay = %+v, %+v", bundle, replay)
	}
	summary.Failures, summary.FailuresOmitted = summary.Failures[:3], 2
	for _, delivery := range []core.RunBundle{bundle, replay} {
		if !reflect.DeepEqual(delivery.Entries[0].StepSummary, &summary) {
			t.Errorf("bundle summary = %+v, want %+v", delivery.Entries[0].StepSummary, summary)
		}
	}
}

func TestCodexSearchDisconnectLeavesSandboxOutcomeUnknown(t *testing.T) {
	h := newSessionFixture(t)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", sandboxEvidenceDisconnectTask)
	result := cliJSON[core.CoordinatorRequest](h, "wait", receipt.RequestID)
	summary := result.StepSummary
	if result.Status != "failed" || !strings.Contains(result.Error, "disconnected") || summary.Failed != 0 ||
		summary.SandboxFailures != 0 || summary.Denied != 0 || len(summary.Failures) != 1 {
		t.Fatalf("disconnected request = %+v", result)
	}
	step := summary.Failures[0]
	if step.Command != "rg needle ." || step.ExitCode != nil || step.SandboxEvidence != core.SandboxUnknown ||
		step.Reason != "No final command result was reported." || step.NextCheck == "" || step.LikelySandbox {
		t.Errorf("unfinished search = %+v", step)
	}
}

func sandboxEvidenceFixture(dec *json.Decoder, enc *json.Encoder, turn string) error {
	type packet map[string]any
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	emit := func(method string, id int, params packet) error {
		params["threadId"], params["turnId"] = "thread", turn
		event := packet{"method": method, "params": params}
		if id != 0 {
			event["id"] = id
		}
		return enc.Encode(event)
	}
	command := func(id, call, status, output string, exitCode *int) error {
		return emit("item/completed", 0, packet{"item": packet{
			"id": id, "type": "commandExecution", "command": call, "status": status,
			"exitCode": exitCode, "aggregatedOutput": output,
		}})
	}

	if err := command("reported", "rg needle protected", "failed", "Command denied by sandbox", nil); err != nil {
		return err
	}
	// This callback triggers the existing branch guard. No shell command runs.
	const blocked = "git switch -c synthetic && rg needle ."
	if err := emit("item/commandExecution/requestApproval", 912, packet{
		"itemId": "policy-denial", "command": blocked, "cwd": cwd,
	}); err != nil {
		return err
	}
	var response struct {
		ID     int
		Result struct{ Decision string }
	}
	if err := dec.Decode(&response); err != nil {
		return err
	}
	if response.ID != 912 || response.Result.Decision != "decline" {
		return fmt.Errorf("branch policy callback response = %+v", response)
	}
	var steer struct{ Method string }
	if err := dec.Decode(&steer); err != nil {
		return err
	}
	if steer.Method != "turn/steer" {
		return fmt.Errorf("expected branch policy steer, got %q", steer.Method)
	}
	if err := command("policy-denial", blocked, "declined", "", nil); err != nil {
		return err
	}
	one, two := 1, 2
	if err := command("suspected", "rg needle private", "failed", "rg: private: Permission denied", &two); err != nil {
		return err
	}
	if err := command("no-match", "rg needle .", "failed", "", &one); err != nil {
		return err
	}
	if err := command("missing", "rg needle missing", "failed", "rg: missing: No such file or directory", &two); err != nil {
		return err
	}
	return emit("item/completed", 0, packet{"item": packet{"type": "agentMessage", "text": "Search results ready."}})
}
