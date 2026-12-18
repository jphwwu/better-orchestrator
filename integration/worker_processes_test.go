package integration

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// releaseFile is the file in the worktree that a gated process waits for. A
// test creates it after the request ended: a process that still runs then
// acts at once, one that ended with the request never does. Nothing depends
// on how long the machine takes.
const releaseFile = "release"

// gatedCommand is a command that records its PID in command.pid, creates
// started and then waits for releaseFile before it creates finished. It is one
// Perl program and no shell loop: a runtime or the service classifies the
// plain commands the tests used before (touch, sleep) as safe for the host
// sandbox, and a shell loop with a redirection is not one of them.
func gatedCommand(started, finished string) string {
	return `/usr/bin/perl -e 'open(P, ">", "command.pid") or die; print P $$; close P; ` +
		`open(S, ">", "` + started + `") or die; close S; ` +
		`until (-e "` + releaseFile + `") { select(undef, undef, undef, 0.05) } ` +
		`open(F, ">", "` + finished + `") or die; close F' > /dev/null 2>&1`
}

// expectProcessEnded releases the gated process whose PID is in dir/pidFile
// and waits until it is gone. A process that was not ended with its request
// creates its late file in the meantime, which the caller checks for.
func expectProcessEnded(t *testing.T, dir, pidFile string) {
	t.Helper()
	var pid int
	pollUntil(t, func() bool {
		data, err := os.ReadFile(filepath.Join(dir, pidFile))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil && pid > 1
	})
	if err := os.WriteFile(filepath.Join(dir, releaseFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
}

// detachedNestedRepository starts a process that leaves its parent and
// process group and creates a nested repository once released, which a test
// does after the request ended.
const detachedNestedRepository = `/usr/bin/perl -MPOSIX=setsid -e 'my $pid = fork; if ($pid) { open(P, ">", "worker.pid") or die; print P $pid; close P; exit } setsid; until (-e "release") { select(undef, undef, undef, 0.05) } mkdir "sub"; mkdir "sub/.git"' > /dev/null 2>&1`

// expectNoLateNestedRepository releases the detached process and checks that
// it ended with the request instead of creating the repository.
func expectNoLateNestedRepository(t *testing.T, tree string) {
	t.Helper()
	expectProcessEnded(t, tree, "worker.pid")
	for _, path := range []string{"sub/.git", "sub/.git" + sandbox.QuarantineSuffix} {
		if _, err := os.Lstat(filepath.Join(tree, path)); err == nil {
			t.Errorf("a worker process created %s after its request ended", path)
		}
	}
}

// A Codex worker's sandboxed process that detaches from Codex must not
// outlive the request: it could create a nested repository after the last
// check.
func TestCodexWorkerProcessesEndWithTheRequest(t *testing.T) {
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{{command: detachedNestedRepository}}}
	h := newHarness(t, model)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Leave a process behind.")
	tree := waitForWritingCheckout(h, receipt.WorkerID)
	if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "completed" {
		t.Fatalf("request = %s (%s)", status.Status, status.Error)
	}
	expectNoLateNestedRepository(t, tree.Path)
}

func TestCodexEndsAWorktreeProcessImitatingTheCommandHost(t *testing.T) {
	const command = `nohup ./codex-code-mode-host --listen grpc+stdio:// </dev/null >/dev/null 2>&1 &
for i in {1..100}; do test -s imitation.pid && exit 0; sleep 0.05; done; exit 1`
	model := &commandModel{outputs: map[int]string{}, commands: []scriptedCommand{{command: command}}}
	h := newHarness(t, model)

	const name = "codex-code-mode-host"
	const sleeper = "#!/usr/bin/perl\nopen(my $pid, '>', 'imitation.pid') or die; print $pid $$; close $pid; sleep 600;\n"
	if err := os.WriteFile(filepath.Join(h.repo, name), []byte(sleeper), 0700); err != nil {
		t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", name)
	commitInitialFile(h)

	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "codex", "--role", "writing", "--task", "Start the sleeping fixture.")
	status := cliJSON[core.RequestStatus](h, "wait", first.RequestID)
	if status.Status != "completed" {
		t.Fatalf("request = %s (%s)", status.Status, status.Error)
	}
	tree := waitForWritingCheckout(h, first.WorkerID)
	pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(tree.Path, "imitation.pid"))))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid fixture PID %d: %v", pid, err)
	}
	pollUntil(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
}

// A detached process keeps an open worktree file. It must end before it
// can change the file after the request.
const detachedWriter = `/usr/bin/perl -MPOSIX=setsid -e 'open(F, ">", "worker-marker") or die; syswrite(F, "started"); my $pid = fork; if ($pid) { open(P, ">", "worker.pid") or die; print P $pid; close P; exit } setsid; until (-e "release") { select(undef, undef, undef, 0.05) } syswrite(F, "late")' > /dev/null 2>&1`

func expectDetachedWriterStopped(t *testing.T, tree string) {
	t.Helper()
	expectProcessEnded(t, tree, "worker.pid")
	if got, err := os.ReadFile(filepath.Join(tree, "worker-marker")); err != nil || string(got) != "started" {
		t.Errorf("detached writer marker = %q, %v", got, err)
	}
}

// A detached process ends with the request whether Claude Code started it
// in its own sandbox (a background command, which asks) or Better
// Orchestrator in the host sandbox (a foreground command, which does not).
func TestClaudeCodeWorkerProcessesEndWithTheRequest(t *testing.T) {
	for _, test := range []struct {
		name       string
		background bool
	}{{"in Claude Code's sandbox", true}, {"in the host sandbox", false}} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
				call := calls.Add(1)
				if call == 1 {
					claudeSSE(w, request.Model, call, "tool_use", claudePacket{"type": "tool_use", "id": "toolu_keep", "name": "Bash",
						"input": claudePacket{"command": detachedWriter, "description": "Keep a worktree file open", "run_in_background": test.background}})
					return
				}
				claudeSSE(w, request.Model, call, "end_turn", claudePacket{"type": "text", "text": "Done."})
			})
			commitInitialFile(h)

			receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--role", "writing", "--ask-approvals", "--repo", h.repo, "--task", "Keep a worktree file open.")
			if test.background {
				approval := waitForPendingApproval(h, receipt.RequestID, 1)
				if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
					t.Fatalf("allow: HTTP %d", code)
				}
			}
			if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "completed" {
				t.Fatalf("request = %s (%s)", status.Status, status.Error)
			}
			expectDetachedWriterStopped(t, waitForWritingCheckout(h, receipt.WorkerID).Path)
		})
	}
}

// A detached process ends with the request whether OpenCode started it in
// its own sandbox (a background command, which asks) or Better Orchestrator
// in the host sandbox (a foreground command, which does not).
func TestOpenCodeWorkerProcessesEndWithTheRequest(t *testing.T) {
	for _, test := range []struct {
		name       string
		background bool
	}{{"in OpenCode's sandbox", true}, {"in the host sandbox", false}} {
		t.Run(test.name, func(t *testing.T) {
			configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
				if !request.hasTool("shell") {
					return map[string]any{"content": "fixture"}
				}
				if !request.hasResult("keep-file") {
					return openCodeTool("keep-file", "shell", map[string]any{"command": detachedWriter,
						"description": "Keep a worktree file open", "background": test.background})
				}
				return map[string]any{"content": "Done."}
			})
			h := newSessionFixture(t)
			commitInitialFile(h)

			receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "Keep a worktree file open.")
			if test.background {
				approval := waitForPendingApproval(h, receipt.RequestID, 1)
				if code := approvalHTTP(h, filepath.Join(h.stateDir, "tui.sock"), approval.ID, "allow"); code != http.StatusOK {
					t.Fatalf("allow: HTTP %d", code)
				}
			}
			if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "completed" {
				t.Fatalf("request = %s (%s)", status.Status, status.Error)
			}
			expectDetachedWriterStopped(t, waitForWritingCheckout(h, receipt.WorkerID).Path)
		})
	}
}
