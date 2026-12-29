package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	gitConcurrencyBusyTask        = "Keep one worker active until it is canceled."
	gitConcurrencyReadyTask       = "Get ready."
	gitConcurrencyCreateTask      = "Prepare the checkout."
	gitConcurrencyInspectTask     = "Prepare the checkout for review."
	gitConcurrencyNewTask         = "Finish an independent request."
	gitConcurrencyIndependentTask = "Work while Git is blocked."
	gitConcurrencyFollowUpTask    = "Use the inspected checkout again."
)

func TestGitWorktreeOperationsLeaveOtherWorkersResponsive(t *testing.T) {
	for _, operation := range []string{"create", "inspect", "remove"} {
		t.Run(operation, func(t *testing.T) {
			gate := gateGitOperation(t, operation)
			defer gate.unblock(t)
			h := newSessionFixture(t)
			commitInitialFile(h)

			task := []string{"start", "--repo", h.repo, "--task", gitConcurrencyBusyTask, "--submission-id", "independent-worker"}
			other := cliJSON[testReceipt](h, task...)
			pollUntil(t, func() bool {
				return cliJSON[testRequest](h, "status", other.RequestID).Status == "working"
			})
			var terminal *terminalOutput
			var pendingStart *exec.Cmd
			var target testReceipt
			var tree workerCheckout
			// The bound is for the service, not for a runtime's start, which
			// takes seconds of its own: this worker is ready before Git blocks.
			var ready testReceipt
			warmUp := func() {
				ready = cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", gitConcurrencyReadyTask)
				if result := cliJSON[testRequest](h, "wait", ready.RequestID); result.Status != "completed" {
					t.Fatalf("independent worker = %+v", result)
				}
			}
			if operation == "create" {
				warmUp()
				gate.enable(t)
				pendingStart = h.command("start", "--repo", h.repo, "--role", "writing", "--task", gitConcurrencyCreateTask, "--submission-id", "gated-write")
				if err := pendingStart.Start(); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if pendingStart.ProcessState == nil {
						gate.unblock(t)
						_ = pendingStart.Wait()
					}
				}()
			} else {
				target = cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", gitConcurrencyInspectTask)
				if result := cliJSON[testRequest](h, "wait", target.RequestID); result.Status != "completed" {
					t.Fatalf("writing request = %+v", result)
				}
				tree = findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), target.WorkerID)
				warmUp()
				useFlatWorkerList(h)
				terminal = openTerminal(h)
				terminal.expect(h.context, t, gitConcurrencyBusyTask)
				beforeSelection := len(terminal.contents())
				terminal.typeKeys(t, "\x1b[B")
				terminal.expectAfter(h.context, t, beforeSelection, gitConcurrencyInspectTask)
				if operation == "inspect" {
					gate.enable(t)
				}
				terminal.typeKeys(t, previewCleanupKey)
				if operation == "remove" {
					terminal.expect(h.context, t, "r Remove worktree")
					gate.enable(t)
					terminal.typeKeys(t, "r")
				}
			}

			waitingForGit := time.Now()
			pollUntil(t, func() bool {
				_, err := os.Stat(gate.entered)
				return err == nil
			})

			ctx, cancel := context.WithTimeout(h.context, quickCLIBound)
			defer cancel()
			gitBlocked := time.Now()
			t.Logf("%s Git command reached its gate after %s", operation, gitBlocked.Sub(waitingForGit))
			quickCLI := *h
			quickCLI.context = ctx
			if got := cliJSON[testReceipt](&quickCLI, task...); got != other {
				t.Fatalf("cached receipt while Git was blocked = %+v, want %+v", got, other)
			}
			if got := cliJSON[cancelReceipt](&quickCLI, "cancel", other.WorkerID); got.WorkerID != other.WorkerID {
				t.Fatalf("independent cancellation while Git was blocked = %+v", got)
			}

			readOnly := cliJSON[testReceipt](&quickCLI, "start", "--repo", h.repo, "--task", gitConcurrencyNewTask)
			independent := cliJSON[testReceipt](&quickCLI, "submit", "--worker", ready.WorkerID, "--task", gitConcurrencyIndependentTask)
			if result := cliJSON[testRequest](&quickCLI, "wait", independent.RequestID); result.Reply != reply {
				t.Fatalf("independent result while Git was blocked = %+v", result)
			}

			switch operation {
			case "create":
				out, err := quickCLI.command("submit", "--worker", readOnly.WorkerID, "--task", "Reuse an in-flight submission ID.", "--submission-id", "gated-write").CombinedOutput()
				if err == nil || !strings.Contains(string(out), "different submission") {
					t.Fatalf("another submission reused the reserved ID: %v: %s", err, out)
				}
			case "inspect":
				followUp := cliJSON[testReceipt](&quickCLI, "submit", "--worker", target.WorkerID, "--task", gitConcurrencyFollowUpTask)
				if followUp.WorkerID != target.WorkerID || followUp.RequestID == "" || followUp.RequestID == target.RequestID {
					t.Fatalf("inspection follow-up receipt = %+v, original = %+v", followUp, target)
				}
				t.Logf("inspected worker accepted follow-up %s after %s", followUp.RequestID, time.Since(gitBlocked))
				if result := cliJSON[testRequest](&quickCLI, "wait", followUp.RequestID); result.Status != "completed" {
					t.Fatalf("follow-up while the checkout was being inspected = %+v", result)
				}
			case "remove":
				for _, attempt := range [][]string{
					{"submit", "--worker", target.WorkerID, "--task", "Resume working."},
					{"start", "--repo", tree.Path, "--task", "Inspect the checkout being removed."},
				} {
					out, err := quickCLI.command(attempt...).CombinedOutput()
					if err == nil || !strings.Contains(string(out), "being removed") {
						t.Fatalf("checkout accepted work during removal: %v: %s", err, out)
					}
				}
			}

			var beforeRelease int
			if operation == "inspect" {
				beforeRelease = len(terminal.contents())
			}
			released := time.Now()
			gate.unblock(t)
			switch operation {
			case "create":
				if err := pendingStart.Wait(); err != nil {
					t.Fatalf("writing start did not finish: %v", err)
				}
			case "inspect":
				terminal.expectAfter(h.context, t, beforeRelease, "Worker accepted a request during inspection")
				t.Logf("inspection result visible %s after release", time.Since(released))
			case "remove":
				terminal.expect(h.context, t, "Worktree removed")
			}
			if result := cliJSON[testRequest](h, "wait", readOnly.RequestID); result.Reply != reply {
				t.Fatalf("worker started while Git was blocked = %+v", result)
			}
		})
	}
}

type gitGate struct {
	enabled, entered, release string
}

func gateGitOperation(t *testing.T, operation string) gitGate {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gate := gitGate{
		enabled: filepath.Join(dir, "enabled"),
		entered: filepath.Join(dir, "entered"),
		release: filepath.Join(dir, "release"),
	}

	pattern := map[string]string{
		"create":  " worktree add --no-track ",
		"inspect": " core.fsmonitor=false status --porcelain=v1 -z --no-renames --untracked-files=all --ignored=matching ",
		"remove":  " worktree remove -- ",
	}[operation]
	script := "#!/bin/sh\n" +
		"case \" $* \" in\n" +
		"*" + shellPath(pattern) + "*)\n" +
		"  if [ -f " + shellPath(gate.enabled) + " ]; then\n" +
		"    touch " + shellPath(gate.entered) + "\n" +
		"    while [ ! -f " + shellPath(gate.release) + " ]; do sleep 0.02; done\n" +
		"  fi;;\n" +
		"esac\n" +
		"exec " + shellPath(git) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return gate
}

func (g gitGate) enable(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(g.enabled, nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func (g gitGate) unblock(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(g.release, nil, 0600); err != nil {
		t.Error(err)
	}
}

// quickCLIBound is how long a CLI call may take while Git is blocked. The bound
// is the behavior under test: the CLI stays responsive instead of waiting for
// the blocked Git, which the service ends itself only after cleanupTimeout
// (10 s). It is wide enough for a loaded machine and below that timeout.
const quickCLIBound = 8 * time.Second
