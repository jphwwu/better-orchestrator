package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

func TestNetworkFailuresKeepTheirDiagnosticLine(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"ENOTFOUND host", "getaddrinfo failed", "Name or service not known", "nodename nor servname provided", "Failed to establish a new connection", "Network is unreachable"} {
		reason, evidence := failureOutput("Starting client\n" + line)
		if evidence != SandboxSuspected || reason != line {
			t.Errorf("%q: reason %q, sandbox evidence %s", line, reason, evidence)
		}
	}
}

func TestCoordinatorChoosesFailedStepReason(t *testing.T) {
	t.Parallel()
	exit := 1
	for _, tt := range []struct {
		name, output, reason string
		exitCode             *int
		sandbox              bool
	}{
		{name: "file names", output: "fonts/Geist-Variable.woff2\nsrc/error.go\nfatal_test.go\nerror.go\nFAIL.txt",
			exitCode: &exit, reason: "no error message recognized (exit code 1)"},
		{name: "case matters for fail and exception names", output: "fail\nFail: x\nparse_error\nfatal: bad revision",
			exitCode: &exit, reason: "fatal: bad revision"},
		{name: "indented search hit", output: "src/config.go:42:    error: nil,\nfatal: bad revision",
			exitCode: &exit, reason: "fatal: bad revision"},
		{name: "tab-indented search hit", output: "src/config.go:42:\terror: nil,\nfatal: bad revision",
			exitCode: &exit, reason: "fatal: bad revision"},
		{name: "compiler with no space after location", output: "main.c:12:5:error: expected expression",
			exitCode: &exit, reason: "main.c:12:5:error: expected expression"},
		{name: "pytest", output: "starting tests\nFAILED tests/x.py::t\nsummary",
			exitCode: &exit, reason: "FAILED tests/x.py::t"},
		{name: "TypeScript", output: "building\nerror TS2304: Cannot find name 'value'.",
			exitCode: &exit, reason: "error TS2304: Cannot find name 'value'."},
		{name: "TypeScript with a location", output: "main.ts(1,1): error TS2304: Cannot find name 'value'.",
			exitCode: &exit, reason: "main.ts(1,1): error TS2304: Cannot find name 'value'."},
		{name: "npm", output: "installing\nnpm ERR! unable to resolve dependency tree",
			exitCode: &exit, reason: "npm ERR! unable to resolve dependency tree"},
		{name: "search hits", output: "src/error.go:42:var fatal = false\nnotes.txt:12:some error, FAIL or panic",
			exitCode: &exit, reason: "no error message recognized (exit code 1)"},
		{name: "Rust path before the error", output: "src/lib.rs:3:use std::error::Error;\nfatal: bad revision 'x'",
			exitCode: &exit, reason: "fatal: bad revision 'x'"},
		{name: "GitHub Actions", output: "building\n::error::Build failed",
			exitCode: &exit, reason: "::error::Build failed"},
		{name: "Go test", output: "ok  example.com/other\n--- FAIL: TestBuild (0.01s)\nFAIL\texample.com/build\t0.01s",
			exitCode: &exit, reason: "--- FAIL: TestBuild (0.01s)"},
		{name: "unmarked FAIL", output: "starting tests\nFAIL: TestBuild\nsummary",
			exitCode: &exit, reason: "FAIL: TestBuild"},
		{name: "compiler", output: "building\nmain.c:12:5: error: expected expression\n  ^",
			exitCode: &exit, reason: "main.c:12:5: error: expected expression"},
		{name: "Go compiler", output: "# example.com/build\n./main.go:8:2: undefined: missing",
			exitCode: &exit, reason: "./main.go:8:2: undefined: missing"},
		{name: "Python traceback", output: "Traceback (most recent call last):\n  File \"build.py\", line 7, in <module>\n    int('abc')\nValueError: invalid literal for int() with base 10: 'abc'",
			exitCode: &exit, reason: "ValueError: invalid literal for int() with base 10: 'abc'"},
		{name: "panic", output: "started\npanic: broken invariant\ngoroutine 1 [running]:",
			exitCode: &exit, reason: "panic: broken invariant"},
		{name: "fatal", output: "Checking repository\nfatal: bad revision 'missing'",
			exitCode: &exit, reason: "fatal: bad revision 'missing'"},
		{name: "missing file", output: "starting\ncat: missing: No such file or directory",
			exitCode: &exit, reason: "cat: missing: No such file or directory"},
		{name: "missing command", output: "starting\nzsh:1: command not found: missing",
			exitCode: &exit, reason: "zsh:1: command not found: missing"},
		{name: "rg without a match", exitCode: &exit, reason: "no error message recognized (exit code 1)"},
		{name: "unknown exit code", output: "building", reason: "no error message recognized"},
		{name: "stderr error wins", output: "FAIL: stdout test\n[stderr]\nstarting\nerror: bad config\ncleanup",
			exitCode: &exit, reason: "error: bad config"},
		{name: "stdout error wins over plain stderr", output: "starting\nFAIL: TestBuild\n[stderr]\ncleanup",
			exitCode: &exit, reason: "FAIL: TestBuild"},
		{name: "last stderr line", output: "stdout\n[stderr]\nstarting\nsee build log\n\n[Better Orchestrator ran this command in its host sandbox: no network; exit code 1.]",
			exitCode: &exit, reason: "see build log"},
		{name: "sandbox evidence wins", output: "FAIL: stdout test\n[stderr]\nerror: bad config\n[Better Orchestrator ran this command in its host sandbox: no network; exit code 1. Seatbelt denied: file-read-data /outside.]",
			exitCode: &exit, reason: "file-read-data /outside.", sandbox: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status := RequestStatus{Request: Request{ToolGroups: []ToolGroup{{
				Kind: "exec", Status: failed, ExitCode: tt.exitCode, Output: tt.output,
			}}}}
			summary := status.CoordinatorResult(false).StepSummary
			if len(summary.Failures) != 1 {
				t.Fatalf("failures = %+v, want one", summary.Failures)
			}
			got := summary.Failures[0]
			if got.Reason != tt.reason || got.LikelySandbox != tt.sandbox {
				t.Errorf("reason = %q, likely sandbox = %t, want %q, %t", got.Reason, got.LikelySandbox, tt.reason, tt.sandbox)
			}
			if tt.sandbox && (summary.SandboxFailures != 1 || summary.OrdinaryFailures != 0) {
				t.Errorf("sandbox failure counts = %+v", summary)
			}
		})
	}
}

func TestCoordinatorShowsLikelySandboxFailureEvidence(t *testing.T) {
	t.Parallel()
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
				Command  string          `json:"command"`
				Error    string          `json:"error"`
				Reason   string          `json:"reason"`
				Likely   bool            `json:"likely_sandbox"`
				Evidence SandboxEvidence `json:"sandbox_evidence"`
			} `json:"failures"`
		} `json:"step_summary"`
	}
	if err := json.Unmarshal(mustJSON(t, status.CoordinatorResult(false)), &result); err != nil {
		t.Fatal(err)
	}
	summary := result.StepSummary
	// The denied approvals belong to policy. A host run that failed before
	// its fallback was denied still carries a separate sandbox diagnostic.
	if summary.Failed != 3 || summary.Ordinary != 3 || summary.Sandbox != 2 || summary.Denied != 2 || len(summary.Failures) != 6 {
		t.Fatalf("step summary = %+v", summary)
	}
	network, write, test, tool, refusal, missing := summary.Failures[0], summary.Failures[1], summary.Failures[2], summary.Failures[3], summary.Failures[4], summary.Failures[5]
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
	if refusal.Evidence != SandboxConfirmed || refusal.Reason != "approvals are off" || refusal.Likely {
		t.Errorf("policy refusal = %+v", refusal)
	}
	if missing.Likely {
		t.Errorf("missing file classified as a likely sandbox failure: %+v", missing)
	}
}

func TestOnlyStructuredPolicyDenialConfirmsSandboxEvidence(t *testing.T) {
	t.Parallel()
	const report = "[Better Orchestrator ran this command in its host sandbox: no network; exit code 1. Seatbelt denied: file-read-data /outside.]"
	request := Request{Status: failed, ToolGroups: []ToolGroup{
		{Kind: "exec", Status: failed, Output: report},
		{Kind: "exec", Status: "declined", Output: "Command denied by sandbox"},
		{Kind: "exec", Status: "declined"},
		{Kind: "exec", ItemID: "fallback", Status: failed},
		{Kind: "exec", Status: "declined", Refusal: "Branch policy refused the requested switch."},
	}, Approvals: []Approval{
		{State: "denied", Operation: runtime.Operation{
			Kind: runtime.HostSandboxDenialKind, ItemID: "fallback",
			Denials: []string{"Seatbelt did not confirm that it reported every denial in time"},
		}},
	}}
	summary := (RequestStatus{Request: request.snapshot()}).CoordinatorResult(false).StepSummary
	if summary.Failed != 1 || summary.SandboxFailures != 2 || summary.Denied != 4 || len(summary.Failures) != 5 {
		t.Fatalf("summary = %+v", summary)
	}
	for i, want := range []SandboxEvidence{SandboxReported, SandboxReported, SandboxUnknown, SandboxSuspected, SandboxConfirmed} {
		if got := summary.Failures[i].SandboxEvidence; got != want {
			t.Errorf("failure %d evidence = %q, want %q", i, got, want)
		}
	}
}

func TestStandaloneStatusWithManyFailuresKeepsTheError(t *testing.T) {
	t.Parallel()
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
