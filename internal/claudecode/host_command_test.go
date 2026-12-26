//go:build darwin

package claudecode

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// hostLauncher returns a writing worker's launcher with a worktree and the
// host sandbox's private and report directories, all owned by the test.
func hostLauncher(t *testing.T) launcher {
	t.Helper()
	checkout := sandboxtest.HostTempDir(t)
	hostDirs, reports, err := newHostDirectories(sandboxtest.HostTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	return launcher{
		checkout: checkout, hostDirs: hostDirs, reports: reports,
		scope: &sandbox.Scope{Checkout: checkout, Commits: true, LookPath: exec.LookPath},
	}
}

type permissionAnswer struct {
	decision controlDecision
	err      error
}

// askPermission sends one Bash permission request and returns the stream
// and a channel with the answer Claude Code would read.
func askPermission(t *testing.T, launch launcher, command string, observer *runtime.ApprovalObserver) (*controlStream, <-chan permissionAnswer) {
	t.Helper()
	stream, reply, err := newControlStream(t.Context(), &exec.Cmd{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reply.Close() })
	t.Cleanup(stream.close)

	answers := make(chan permissionAnswer, 1)
	go func() {
		var response struct {
			Response struct{ Response controlDecision }
		}
		err := json.NewDecoder(reply).Decode(&response)
		answers <- permissionAnswer{response.Response.Response, err}
	}()

	input, err := json.Marshal(map[string]any{"command": command, "description": "Run the check"})
	if err != nil {
		t.Fatal(err)
	}
	if observer == nil {
		observer = &runtime.ApprovalObserver{Pending: func(_ string, op runtime.Operation, _ func(runtime.Decision) error) {
			t.Errorf("the command was offered for approval: %+v", op)
		}}
	}
	if err := stream.requestPermission("1", controlRequest{ToolName: "Bash", ToolUseID: "toolu_host", Input: input}, launch, observer); err != nil {
		t.Fatal(err)
	}
	return stream, answers
}

func awaitAnswer(t *testing.T, answers <-chan permissionAnswer) controlDecision {
	t.Helper()
	select {
	case answer := <-answers:
		if answer.err != nil {
			t.Fatal(answer.err)
		}
		return answer.decision
	case <-time.After(30 * time.Second):
		t.Fatal("Claude Code received no answer")
		return controlDecision{}
	}
}

// display runs the command Claude Code would run instead of the original
// and returns its combined output and exit status.
func display(t *testing.T, decision controlDecision) (string, string, int) {
	t.Helper()
	var input struct{ Command string }
	if decision.Behavior != "allow" || json.Unmarshal(decision.UpdatedInput, &input) != nil {
		t.Fatalf("expected an allow with a display command, got %+v", decision)
	}
	output, err := exec.Command("/bin/zsh", "-f", "-c", input.Command).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return input.Command, string(output), exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	return input.Command, string(output), 0
}

func TestClaudeCodeRunsAForegroundCommandOnceInTheHostSandboxAndShowsItsResult(t *testing.T) {
	launch := hostLauncher(t)
	stream, answers := askPermission(t, launch, "printf 'out\\n'; printf 'err\\n' >&2; printf x >> ran-once; exit 3", nil)

	command, output, code := display(t, awaitAnswer(t, answers))
	if code != 3 {
		t.Errorf("display command exited %d, want the host command's 3", code)
	}
	if exit := stream.takeHostExit("toolu_host"); exit == nil || *exit != 3 {
		t.Error("the matching Claude Code tool did not receive the host command's exit code")
	}
	if !strings.HasPrefix(output, "out\n[stderr]\nerr\n") || !strings.Contains(output, "host sandbox") {
		t.Errorf("display output:\n%s", output)
	}
	if strings.Contains(command, "ran-once") || !strings.HasPrefix(command, "/bin/cat -- '"+launch.reports+"/") {
		t.Errorf("the display command is not the fixed host-owned one: %s", command)
	}
	if data, err := os.ReadFile(filepath.Join(launch.checkout, "ran-once")); err != nil || string(data) != "x" {
		t.Errorf("the command did not run exactly once in the worktree: %q %v", data, err)
	}
}

func TestClaudeCodeDoesNotRetryAfterAHostWriteReportedOnlyByCallback(t *testing.T) {
	launch := hostLauncher(t)
	t.Setenv("HOME", sandboxtest.HostTempDir(t))
	f := startControlledTurn(t, t.Context(), nil, launch)
	f.emit(`{"type":"control_request","request_id":"write","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"toolu_write","input":{"command":"printf x >> ran-once"}}}`)

	deadline := time.After(30 * time.Second)
	answered := false
	for !answered {
		select {
		case message := <-f.written:
			answered = message["type"] == "control_response"
		case <-deadline:
			t.Fatal("host write did not return a permission response")
		}
	}

	if data, err := os.ReadFile(filepath.Join(launch.checkout, "ran-once")); err != nil || string(data) != "x" {
		t.Fatalf("host write = %q, %v; want one write before the provider rejects the login", data, err)
	}
	f.emit(`{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"API Error: 401 OAuth token has expired","session_id":"session-1"}`)
	if err := f.finished(); err != nil {
		t.Fatal(err)
	}
	if !f.turn.loginRejected() || f.turn.retrySafe() {
		t.Fatalf("loginRejected = %t, retrySafe = %t; the callback already wrote to the worktree", f.turn.loginRejected(), f.turn.retrySafe())
	}
}

func TestClaudeCodeShowsASuccessfulHostRunAsSuccess(t *testing.T) {
	_, answers := askPermission(t, hostLauncher(t), "go version >/dev/null && echo built", nil)

	_, output, code := display(t, awaitAnswer(t, answers))
	if code != 0 || !strings.HasPrefix(output, "built\n") {
		t.Errorf("display exited %d with:\n%s", code, output)
	}
}

// fallback runs a command the host sandbox denies and returns the pending
// fallback approval, its answer function and the channel with Claude
// Code's answer.
func fallback(t *testing.T) (runtime.Operation, func(runtime.Decision) error, <-chan permissionAnswer, string) {
	t.Helper()
	secret := filepath.Join(sandboxtest.HostTempDir(t), "secret.txt")
	if err := os.WriteFile(secret, []byte("test-owned secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	type pending struct {
		operation runtime.Operation
		answer    func(runtime.Decision) error
	}
	offered := make(chan pending, 1)
	observer := &runtime.ApprovalObserver{Pending: func(_ string, op runtime.Operation, answer func(runtime.Decision) error) {
		offered <- pending{op, answer}
	}}
	// A script of the worktree is grantable; what it reads is not visible
	// in the command.
	launch := hostLauncher(t)
	if err := os.WriteFile(filepath.Join(launch.checkout, "probe.sh"), []byte("#!/bin/sh\ncat "+secret+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	command := "./probe.sh"
	_, answers := askPermission(t, launch, command, observer)

	select {
	case got := <-offered:
		return got.operation, got.answer, answers, command
	case answer := <-answers:
		t.Fatalf("Claude Code was answered without the user: %+v", answer)
	case <-time.After(30 * time.Second):
		t.Fatal("no fallback approval")
	}
	return runtime.Operation{}, nil, nil, ""
}

func TestClaudeCodeAsksAfterAHostSandboxDenial(t *testing.T) {
	operation, _, _, command := fallback(t)

	if operation.Kind != runtime.HostSandboxDenialKind || operation.Command != command || operation.ItemID != "toolu_host" {
		t.Errorf("fallback approval = %+v", operation)
	}
	if !strings.Contains(strings.Join(operation.Denials, "\n"), "secret.txt") {
		t.Errorf("the approval does not show what Seatbelt denied: %q", operation.Denials)
	}
	if !strings.Contains(operation.Rights, "as the first run left it") || !strings.Contains(operation.Rights, "with the network") {
		t.Errorf("the rights do not say that the second run uses the worktree as the first left it: %q", operation.Rights)
	}
	if operation.Grant != "./probe.sh *" || operation.GrantRights != runtime.HostSandboxGrantRights {
		t.Errorf("grant %q with rights %q", operation.Grant, operation.GrantRights)
	}
}

func TestClaudeCodeRunsTheCommandAgainInItsProfileAfterAllowOnce(t *testing.T) {
	_, answer, answers, command := fallback(t)
	if err := answer(runtime.AllowOnce); err != nil {
		t.Fatal(err)
	}

	decision := awaitAnswer(t, answers)
	var input struct{ Command string }
	if decision.Behavior != "allow" || json.Unmarshal(decision.UpdatedInput, &input) != nil || input.Command != command {
		t.Errorf("Allow once answered %+v, want the original command", decision)
	}
}

func TestClaudeCodeGivesTheFirstResultAfterDeny(t *testing.T) {
	_, answer, answers, _ := fallback(t)
	if err := answer(runtime.Deny); err != nil {
		t.Fatal(err)
	}

	_, output, code := display(t, awaitAnswer(t, answers))
	if code != 1 || !strings.Contains(output, "Operation not permitted") || !strings.Contains(output, "Seatbelt denied") {
		t.Errorf("Deny showed exit %d with:\n%s", code, output)
	}
}

func TestClaudeCodeEndsAHostRunThatClaudeCodeWithdraws(t *testing.T) {
	launch := hostLauncher(t)
	marker := filepath.Join(launch.checkout, "finished")
	stream, answers := askPermission(t, launch, "sleep 3; touch finished", nil)

	time.Sleep(time.Second)
	started := time.Now()
	stream.withdraw("1", nil)
	stream.close()
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Errorf("closing the stream took %v", elapsed)
	}

	select {
	case answer := <-answers:
		if !errors.Is(answer.err, io.EOF) {
			t.Errorf("Claude Code was answered after withdrawing: %+v", answer)
		}
	case <-time.After(5 * time.Second):
		t.Error("the control stream stayed open")
	}
	time.Sleep(4 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the withdrawn command kept running")
	}
}

// Claude Code can withdraw a request between the end of the host run and
// the fallback approval; the user must not be asked about it afterwards.
func TestClaudeCodeDoesNotAskForARequestClaudeCodeWithdrew(t *testing.T) {
	stream, reply, err := newControlStream(t.Context(), &exec.Cmd{})
	if err != nil {
		t.Fatal(err)
	}
	defer reply.Close()
	observer := &runtime.ApprovalObserver{Pending: func(_ string, op runtime.Operation, _ func(runtime.Decision) error) {
		t.Errorf("a withdrawn request was offered for approval: %+v", op)
	}}

	stream.withdraw("1", observer)
	if err := stream.ask("1", runtime.Operation{Kind: runtime.HostSandboxDenialKind}, pendingAnswer{}, observer); err != nil {
		t.Fatal(err)
	}
	stream.close()
	if data, _ := io.ReadAll(reply); len(data) != 0 {
		t.Errorf("Claude Code was answered for a withdrawn request: %s", data)
	}
}
