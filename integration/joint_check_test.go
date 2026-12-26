package integration

import (
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCLIJointCheckKeepsRepliesUndeliveredAndBlocksAnInteraction(t *testing.T) {
	h := inCodexThread(newSessionFixture(t), deliveryOwnerSession)
	base := commitInitialFile(h)
	alpha := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--commit", "never",
		"--task", independent, "--check", "test ! -f alpha || test ! -f beta")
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

	refs := gitInCheckout(h, h.repo, "show-ref")
	worktrees := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain")
	args := []string{"joint-check", "--repo", h.repo, alpha.WorkerID, beta.WorkerID}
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
