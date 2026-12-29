package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	blockedTestStartTask = "Format the example and attempt the queued test."
	failedTestStartTask  = "Run the fixture test and report its assertion."
	queueStateFixture    = "/private/fixture-queue-state"
	fixtureTestFailure   = "FAIL: TestExpectedValue"
)

func TestCodexQueuedTestStartDiagnosticsAcrossSurfaces(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	const formatCheck = `formatted=$(gofmt -l candidate.go) && test -z "$formatted"`
	const run = "test-start"
	commitInitialFile(h)
	session := connectMCP(h)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "codex", "--role", "writing",
		"--commit", "never", "--run", run, "--check", formatCheck, "--task", blockedTestStartTask)
	tree := waitForWritingCheckout(h, first.WorkerID)
	args := map[string]any{"request_id": first.RequestID}
	pollUntil(t, func() bool {
		active := cliJSON[core.CoordinatorRequest](h, "status", first.RequestID, "--tool-groups")
		return len(active.ToolGroups) == 1 && active.ToolGroups[0].Status == "running"
	})
	// The adapter has run the shell expression, but has yet to report its
	// result. An inspection at this point must not claim what happened.
	pending := cliJSON[core.Diagnosis](h, "diagnose", first.RequestID)
	for _, event := range pending.Timeline {
		if event.Kind == "test_start" {
			t.Fatalf("diagnosis inferred a test result before completion: %+v", event)
		}
	}
	if err := os.WriteFile(filepath.Join(tree.Path, "release-test-result"), nil, 0600); err != nil {
		t.Fatal(err)
	}

	finished := func(requestID string) core.CoordinatorRequest {
		t.Helper()
		var status core.CoordinatorRequest
		pollUntil(t, func() bool {
			status = cliJSON[core.CoordinatorRequest](h, "status", requestID)
			return core.RequestFinished(status.Status)
		})
		shared := mcpJSON[core.CoordinatorRequest](h, session, "request_status", map[string]any{"request_id": requestID})
		if status.Status != "completed" || status.AckID != "" || shared.AckID != "" || status.ResultRead || shared.ResultRead ||
			!reflect.DeepEqual(status.StepSummary, shared.StepSummary) || !reflect.DeepEqual(status.Check, shared.Check) {
			t.Fatalf("CLI status and MCP status: %+v / %+v", status, shared)
		}
		if status.Check == nil || status.Check.Status != "passed" || len(status.Check.Commands) != 1 ||
			status.Check.Commands[0].Command != formatCheck {
			t.Fatalf("independent format check = %+v", status.Check)
		}
		return status
	}
	blocked := finished(first.RequestID).StepSummary
	if blocked.LatestTest != nil || blocked.Failed != 1 || blocked.SandboxFailures != 1 || len(blocked.Failures) != 1 {
		t.Fatalf("queued shell result = %+v", blocked)
	}
	evidence := blocked.Failures[0]
	if evidence.TestStart != core.TestStartBlocked || evidence.TestCheck != "go test" || evidence.ExitCode == nil ||
		*evidence.ExitCode != 125 || !strings.Contains(evidence.NextCheck, "approved host queue") {
		t.Fatalf("queued test evidence = %+v", evidence)
	}
	if got := readFile(t, filepath.Join(tree.Path, "candidate.go")); got != "package fixture\n" {
		t.Fatalf("shell prefix did not edit the file: %q", got)
	}
	if _, err := os.Stat(filepath.Join(tree.Path, "fixture-test-started")); !os.IsNotExist(err) {
		t.Fatalf("queued test touched its start marker: %v", err)
	}

	loseTargetedDelivery(t, h, "diagnose", first.RequestID)
	var cli, mcp core.Diagnosis
	var readers sync.WaitGroup
	readers.Go(func() {
		data, err := h.command("diagnose", first.RequestID).Output()
		if err != nil {
			t.Error(err)
			return
		}
		if err := json.Unmarshal(data, &cli); err != nil {
			t.Error(err)
		}
	})
	mcp = mcpJSON[core.Diagnosis](h, session, "diagnose_request", args)
	readers.Wait()
	if !reflect.DeepEqual(cli.Timeline, mcp.Timeline) {
		t.Fatalf("CLI diagnosis and MCP diagnosis: %+v / %+v", cli.Timeline, mcp.Timeline)
	}
	var diagnosis strings.Builder
	for _, event := range cli.Timeline {
		diagnosis.WriteString(event.Text + "\n")
	}
	for _, want := range []string{evidence.Reason, evidence.NextCheck, "Writer check passed"} {
		if !strings.Contains(diagnosis.String(), want) {
			t.Fatalf("diagnosis lacks %q: %s", want, &diagnosis)
		}
	}
	for _, private := range []string{queueStateFixture, "synthetic-suite", "cp "} {
		if strings.Contains(diagnosis.String(), private) || strings.Contains(fmt.Sprint(evidence), private) {
			t.Fatalf("diagnosis exposed %q", private)
		}
	}

	terminal := openTerminalAt(h, 48, 180)
	terminal.expect(h.context, t, "Check · passed")
	terminal.expect(h.context, t, "1 step")
	terminal.typeKeys(t, "\x0e\x0f") // Focus and expand the request summary.
	terminal.expect(h.context, t, "▸ exec")
	terminal.typeKeys(t, "\x0e\x0f") // Focus and expand the shell step.
	terminal.expect(h.context, t, evidence.Reason)
	terminal.expect(h.context, t, evidence.NextCheck)
	if contents := terminal.contents(); strings.Contains(contents, queueStateFixture) || strings.Contains(contents, "cp ") {
		t.Fatal("terminal exposed the queue directory or the edit command")
	}

	bundle := mcpJSON[core.RunBundle](h, session, "wait_for_run", map[string]any{"run_label": run, "debounce_seconds": 0})
	if len(bundle.Entries) != 1 || bundle.BundleID == "" || bundle.Repeat ||
		bundle.Entries[0].RequestID != first.RequestID || !reflect.DeepEqual(bundle.Entries[0].StepSummary, &blocked) {
		t.Fatalf("inspection consumed or changed the first result: %+v", bundle)
	}

	second := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", failedTestStartTask)
	failed := finished(second.RequestID).StepSummary
	if failed.LatestTest == nil || failed.LatestTest.Result != "failed" || failed.OrdinaryFailures != 1 ||
		len(failed.Failures) != 1 || failed.Failures[0].TestStart != "" || failed.Failures[0].Reason != fixtureTestFailure ||
		failed.Failures[0].ExitCode == nil || *failed.Failures[0].ExitCode != 1 {
		t.Fatalf("executed test evidence = %+v", failed)
	}
	if got := readFile(t, filepath.Join(tree.Path, "fixture-test-started")); got != "started\n" {
		t.Fatalf("test start marker = %q", got)
	}
	terminal.expect(h.context, t, "tests ✕")
	terminal.typeKeys(t, "\x0e\x0f")
	terminal.expect(h.context, t, "▸ exec ./go test")
	terminal.typeKeys(t, "\x0e\x0f")
	terminal.expect(h.context, t, fixtureTestFailure)
}

func queuedTestStartFixture(task, cwd string, emit func(string, map[string]any) error) error {
	const call = "./go test ./synthetic-suite"
	command, action := call, call
	if task == blockedTestStartTask {
		source := "formatted-" + strings.Repeat("x", 170) + ".go"
		action = "cp " + source + " candidate.go"
		command = action + " && ./local-test-queue run isolated 30s --light -- env A=B " + call + " 2>&1"
		for name, content := range map[string]string{
			"go": `#!/bin/sh
[ "$1" = test ] && [ "$2" = ./synthetic-suite ] || exit 99
printf 'started\n' > fixture-test-started
if grep -qx 'package expected' candidate.go; then exit 0; fi
printf '%s\n' '` + fixtureTestFailure + `'
printf '%s\n' 'Operation not permitted'
exit 1
`,
			"local-test-queue": `#!/bin/sh
[ "$1" = run ] && [ "$4" = --light ] && [ "$5" = -- ] && [ "$6" = env ] && [ "$7" = A=B ] && [ "$8" = ./go ] || exit 99
printf '%s\n' "local-test-queue: the queue's folder ` + queueStateFixture + ` cannot be written here (a sandbox, for example of a Codex worker); start the step outside it" >&2
exit 125
`,
			source:         "package fixture\n",
			"candidate.go": "package   fixture\n",
		} {
			if err := os.WriteFile(filepath.Join(cwd, name), []byte(content), 0700); err != nil {
				return err
			}
		}
	}

	item := map[string]any{"id": "test-command", "type": "commandExecution", "command": "/bin/sh -c '" + command + "'",
		"cwd": cwd, "status": "inProgress", "commandActions": []map[string]string{{"command": action}}}
	if err := emit("item/started", map[string]any{"item": item}); err != nil {
		return err
	}
	shell := exec.Command("/bin/sh", "-c", command)
	shell.Dir = cwd
	output, err := shell.CombinedOutput()
	exit, failed := err.(*exec.ExitError)
	if !failed {
		return fmt.Errorf("fixture command should exit nonzero, got %v (%s)", err, output)
	}
	if task == blockedTestStartTask {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		deadline := time.NewTimer(eventDeadline)
		defer deadline.Stop()
	waitForRelease:
		for {
			select {
			case <-deadline.C:
				return fmt.Errorf("test did not release the command result")
			case <-tick.C:
				if _, err := os.Stat(filepath.Join(cwd, "release-test-result")); !os.IsNotExist(err) {
					if err != nil {
						return err
					}
					break waitForRelease
				}
			}
		}
	}
	item["status"], item["exitCode"], item["aggregatedOutput"] = "failed", exit.ExitCode(), string(output)
	if err := emit("item/completed", map[string]any{"item": item}); err != nil {
		return err
	}
	return emit("item/completed", map[string]any{"item": map[string]any{"type": "agentMessage", "text": "Fixture complete."}})
}
