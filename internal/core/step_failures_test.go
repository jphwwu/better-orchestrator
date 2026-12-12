package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

func TestNetworkFailuresKeepTheirDiagnosticLine(t *testing.T) {
	for _, line := range []string{"ENOTFOUND host", "getaddrinfo failed", "Name or service not known", "nodename nor servname provided", "Failed to establish a new connection", "Network is unreachable"} {
		reason, likely := failureOutput("Starting client\n" + line)
		if !likely || reason != line {
			t.Errorf("%q: reason %q, likely sandbox %t", line, reason, likely)
		}
	}
}

func TestCoordinatorShowsLikelySandboxFailureEvidence(t *testing.T) {
	exit := 1
	status := RequestStatus{Request: Request{
		ToolGroups: []ToolGroup{
			{Kind: "exec", Call: "curl https://example.com", Status: failed, ExitCode: &exit,
				Output: "Preparing request\ncurl: (6) Could not resolve host: example.com"},
			{Kind: "exec", ItemID: "write", Call: "touch /outside/file", Status: failed, ExitCode: &exit},
			{Kind: "exec", Call: "make test", Status: failed, ExitCode: &exit,
				Output: "Starting suite\n[stderr]\nassertion failed\n[Better Orchestrator ran this command in its host sandbox: no network; exit code 1.]"},
			{Kind: "MCP tool", Call: "docs/search", Status: failed, Output: "index unavailable"},
			{Kind: "exec", Call: "gh issue list", Status: "declined", Refusal: "approvals are off"},
			{Kind: "exec", Call: "cat /missing", Status: failed, ExitCode: &exit, Output: "cat: /missing: No such file or directory"},
		},
		Approvals: []Approval{{Operation: runtime.Operation{
			Kind: runtime.HostSandboxDenialKind, ItemID: "write", Denials: []string{"touch: file-write-create /outside/file"},
		}, State: "denied"}},
	}}

	var result struct {
		StepSummary struct {
			Failed   int `json:"failed_steps"`
			Ordinary int `json:"ordinary_failed_steps"`
			Sandbox  int `json:"sandbox_failures"`
			Denied   int `json:"denied"`
			Failures []struct {
				Command string `json:"command"`
				Error   string `json:"error"`
				Reason  string `json:"reason"`
				Likely  bool   `json:"likely_sandbox"`
			} `json:"failures"`
		} `json:"step_summary"`
	}
	if err := json.Unmarshal(mustJSON(t, status.CoordinatorResult(false)), &result); err != nil {
		t.Fatal(err)
	}
	summary := result.StepSummary
	// The denied approvals belong to policy. A host run that failed before
	// its fallback was denied still carries a separate sandbox diagnostic.
	if summary.Failed != 3 || summary.Ordinary != 3 || summary.Sandbox != 2 || summary.Denied != 2 || len(summary.Failures) != 5 {
		t.Fatalf("step summary = %+v", summary)
	}
	network, write, test, tool, missing := summary.Failures[0], summary.Failures[1], summary.Failures[2], summary.Failures[3], summary.Failures[4]
	if !network.Likely || network.Reason != "curl: (6) Could not resolve host: example.com" {
		t.Errorf("network failure = %+v", network)
	}
	if !write.Likely || write.Reason != "touch: file-write-create /outside/file" {
		t.Errorf("write failure = %+v", write)
	}
	if test.Likely || test.Reason != "assertion failed" {
		t.Errorf("test failure = %+v", test)
	}
	if tool.Command != "docs/search" || tool.Error != "index unavailable" || tool.Reason != "index unavailable" || tool.Likely {
		t.Errorf("tool failure = %+v", tool)
	}
	if missing.Likely {
		t.Errorf("missing file classified as a likely sandbox failure: %+v", missing)
	}
}

func TestStandaloneStatusWithManyFailuresKeepsTheError(t *testing.T) {
	exit := 1
	var groups []ToolGroup
	for i := range 80 {
		groups = append(groups, ToolGroup{Kind: "exec", Call: fmt.Sprintf("grep -r pattern-%03d %s", i, strings.Repeat("dir/", 40)),
			Status: failed, ExitCode: &exit, Output: strings.Repeat("x", 200) + " no match " + strings.Repeat("y", 400)})
	}
	status := RequestStatus{Request: Request{Status: "failed", Error: "the runtime stopped: boom", ToolGroups: groups}}

	result := status.CoordinatorResult(false)
	if result.Error != "the runtime stopped: boom" {
		t.Fatalf("error = %q, want the whole error", result.Error)
	}
	if got := len(result.StepSummary.Failures); got != 80 {
		t.Fatalf("standalone status lists %d failures, want all 80", got)
	}
}
