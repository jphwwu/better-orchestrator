package integration

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCLIJointCheckKeepsRepliesUndeliveredAndBlocksAnInteraction(t *testing.T) {
	h := inCodexThread(newSessionFixture(t), deliveryOwnerSession)
	base, args, latest, reviewer := prepareCLIJointCheck(h, "test ! -f alpha || test ! -f beta")
	refs := gitInCheckout(h, h.repo, "show-ref")
	worktrees := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain")
	out, err := h.command(args...).Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("joint-check should block the interaction: %s, %v", out, err)
	}
	var report core.JointCheckReport
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("decode joint report: %v, output %s, stderr %s", err, out, exit.Stderr)
	}
	if report.ChecksPassed || report.BaseCommit != base || report.Tree == "" || !slices.Equal(report.Files, []string{"alpha", "beta"}) ||
		len(report.Writers) != 2 || report.Writers[0].RequestID != latest[0].RequestID || report.Writers[1].RequestID != latest[1].RequestID ||
		report.Writers[0].Review == nil || report.Writers[0].Review.ReviewerRequestID != reviewer.RequestID ||
		len(report.Writers[0].Results) != 1 || report.Writers[0].Results[0].ExitCode != 1 ||
		!strings.Contains(report.Blocker, "joint check") {
		t.Fatalf("unexpected joint report: %+v", report)
	}
	if gitInCheckout(h, h.repo, "show-ref") != refs || gitInCheckout(h, h.repo, "worktree", "list", "--porcelain") != worktrees {
		t.Fatal("joint-check changed the original repository's refs or worktrees")
	}
	deliverable := waitForDelivery(h)
	for _, request := range latest {
		if !slices.ContainsFunc(deliverable, func(entry testRequest) bool { return entry.RequestID == request.RequestID }) {
			t.Fatalf("inspection consumed %s, subsequent wait returned %+v", request.RequestID, deliverable)
		}
	}
}

func prepareCLIJointCheck(h *harness, check string) (string, []string, []testReceipt, testReceipt) {
	t := h.t
	t.Helper()
	base := commitInitialFile(h)
	alpha := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--commit", "never",
		"--task", independent, "--check", check)
	beta := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--commit", "never",
		"--task", independent, "--check", "test -f shared.txt")
	latest := make([]testReceipt, 2)
	for i, writer := range []testReceipt{alpha, beta} {
		waitForDeliveryWorkerReady(h, writer.WorkerID)
		checkout := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), writer.WorkerID)
		file := []string{"alpha", "beta"}[i]
		writeTestFile(t, filepath.Join(checkout.Path, file), "fixture change\n")
		gitInCheckout(h, checkout.Path, "add", file)
		gitInCheckout(h, checkout.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Implement "+file)
		task := []string{readPathReviewWriterTask, independent}[i]
		latest[i] = cliJSON[testReceipt](h, "submit", "--worker", writer.WorkerID, "--task", task)
		pollUntil(t, func() bool {
			status := cliJSON[core.RequestStatus](h, "status", latest[i].RequestID)
			if status.Status == "failed" {
				t.Fatalf("fixture follow-up failed: %s", status.Error)
			}
			return status.Status == "completed"
		})
		waitForDeliveryWorkerReady(h, writer.WorkerID)
	}
	reviewer := cliJSON[testReceipt](h, "review", latest[0].RequestID, "--reviewer-runtime", "codex")
	pollUntil(t, func() bool {
		return cliJSON[core.RequestChanges](h, "changes", latest[0].RequestID).Acceptance.ReviewVerified
	})
	for _, request := range latest {
		if changes := cliJSON[core.RequestChanges](h, "changes", request.RequestID); !changes.Acceptance.Ready {
			t.Fatalf("individual evidence did not pass: %+v", changes)
		}
	}

	args := []string{"joint-check", "--repo", h.repo, alpha.WorkerID, beta.WorkerID}
	return base, args, latest, reviewer
}

func TestCLIJointCheckCleansUpAfterClientDeath(t *testing.T) {
	h := inCodexThread(newSessionFixture(t), deliveryOwnerSession)
	token := rand.Text()
	started, release := token+"-started", token+"-release"
	check := `if test -f alpha && test -f beta; then touch "$TMPDIR/` + started + `"; while ! test -f "$TMPDIR/` + release + `"; do sleep 0.1; done; fi`
	_, args, _, _ := prepareCLIJointCheck(h, check)

	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGKILL, 0} {
		t.Run(sig.String(), func(t *testing.T) {
			command := h.command(args...)
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = command.Process.Kill()
				_ = command.Wait()
			})
			var temp string
			pollUntil(t, func() bool {
				matches, err := filepath.Glob("/private/tmp/better-orchestrator-joint-*/tmp/" + started)
				if err != nil {
					t.Fatal(err)
				}
				if len(matches) != 1 {
					return false
				}
				temp = filepath.Dir(matches[0])
				return true
			})
			if sig == 0 {
				writeTestFile(t, filepath.Join(temp, release), "")
				if err := command.Wait(); err != nil {
					t.Fatalf("joint-check failed: %v, %s, %s", err, &stdout, &stderr)
				}
				var report core.JointCheckReport
				if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || !report.ChecksPassed ||
					len(report.Writers) != 2 || len(report.Writers[0].Results) != 1 || len(report.Writers[1].Results) != 1 {
					t.Fatalf("both sandboxed checks should pass: %s, %v", &stdout, err)
				}
			} else {
				if err := command.Process.Signal(sig); err != nil {
					t.Fatal(err)
				}
				if err := command.Wait(); err == nil {
					t.Fatal("interrupted client reported success")
				}
			}
			pollUntil(t, func() bool {
				_, err := os.Stat(filepath.Dir(temp))
				return errors.Is(err, os.ErrNotExist)
			})
		})
	}
}
