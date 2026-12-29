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
	h := inCodexThread(newSessionFixtureWithHandler(t, nil), deliveryOwnerSession)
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
	h.t.Helper()
	base, args, latest := prepareCLIJointWriters(h, check)
	reviewer := reviewCLIJointWriter(h, latest[0].RequestID)
	return base, args, latest, reviewer
}

func prepareCLIJointWriters(h *harness, check string) (string, []string, []testReceipt) {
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
	for _, request := range latest {
		if changes := cliJSON[core.RequestChanges](h, "changes", request.RequestID); !changes.Acceptance.Ready || changes.Review != nil {
			t.Fatalf("individual evidence did not pass: %+v", changes)
		}
	}

	args := []string{"joint-check", "--repo", h.repo, alpha.WorkerID, beta.WorkerID}
	return base, args, latest
}

func reviewCLIJointWriter(h *harness, id string) testReceipt {
	t := h.t
	t.Helper()
	reviewer := cliJSON[testReceipt](h, "review", id, "--reviewer-runtime", "codex")
	pollUntil(t, func() bool {
		change := cliJSON[core.RequestChanges](h, "changes", id)
		return change.Acceptance.Ready && change.Acceptance.ReviewVerified
	})
	return reviewer
}

func TestCLIJointCheckNamesMissingIndividualReviewAndPendingChanges(t *testing.T) {
	h := inCodexThread(newSessionFixtureWithHandler(t, nil), deliveryOwnerSession)
	_, args, latest := prepareCLIJointWriters(h, "test -f shared.txt")
	reportFor := func(args []string) core.JointCheckReport {
		t.Helper()
		out, err := h.command(args...).Output()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("expected a blocked inspection: %s %v", out, err)
		}
		var report core.JointCheckReport
		if err := json.Unmarshal(out, &report); err != nil {
			t.Fatalf("decode joint report: %v, output %s, stderr %s", err, out, exit.Stderr)
		}
		if report.ChecksPassed || report.ReadyForDecision || report.Tree != "" || report.CombinedReview != nil {
			t.Fatalf("blocked selection advanced to checking or review: %+v", report)
		}
		return report
	}
	// A coordinator may lose its output before reading the blocker. The next
	// readers can inspect either order without consuming the writers' replies.
	loseTargetedDelivery(t, h, args...)
	reversed := slices.Clone(args)
	slices.Reverse(reversed[len(reversed)-2:])
	start := slices.Insert(slices.Clone(args), 1, "--submission-id", "pair", "--reviewer-runtime", "codex")
	for _, selection := range []struct {
		args   []string
		writer testReceipt
	}{{args, latest[0]}, {reversed, latest[1]}, {start, latest[0]}} {
		writer := selection.writer
		report := reportFor(selection.args)
		if !strings.Contains(report.Blocker, "no selected writer has an exact independent review") ||
			!strings.Contains(report.NextAction, "Request an independent review") ||
			!strings.Contains(report.Blocker, writer.RequestID) || !strings.Contains(report.NextAction, writer.RequestID) ||
			strings.Contains(report.NextAction, "service") {
			t.Fatalf("missing review for %s: %+v", writer.RequestID, report)
		}
	}
	terminal := openTerminalWith(h, 30, 120, args...)
	var exit *exec.ExitError
	if err := <-terminal.done; !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("PTY inspection did not exit with a blocker: %v", err)
	}
	pollUntil(t, func() bool {
		out := terminal.contents()
		return strings.Contains(out, "no selected writer has an exact independent review") &&
			strings.Contains(out, "Request an independent review of writer "+latest[0].WorkerID+", current request "+latest[0].RequestID)
	})
	checkout := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), latest[0].WorkerID)
	writeTestFile(t, filepath.Join(checkout.Path, "alpha"), "pending fixture change\n")
	report := reportFor(reversed)
	changes := cliJSON[core.RequestChanges](h, "changes", latest[0].RequestID)
	if changes.Acceptance.Ready || !strings.Contains(report.Blocker, "uncommitted changes") ||
		!strings.Contains(report.Blocker, latest[0].RequestID) ||
		!strings.Contains(report.NextAction, changes.Acceptance.NextAction) || strings.Contains(report.NextAction, "service") {
		t.Fatalf("pending writer changes: %+v, acceptance: %+v", report, changes.Acceptance)
	}
	first, second := startDeliveryWait(h), startDeliveryWait(h)
	a, b := <-first, <-second
	if a.bundle(t) != b.bundle(t) {
		t.Fatal("competing readers received different delivery bundles")
	}
	for _, delivery := range []deliveryOutput{a, b} {
		results := delivery.requests(t)
		if len(results) != 4 {
			t.Fatalf("joint-check consumed a reply or started an unexpected request: %+v", results)
		}
		for _, writer := range latest {
			if !slices.ContainsFunc(results, func(result testRequest) bool { return result.testReceipt == writer }) {
				t.Fatalf("writer request %s missing from %+v", writer.RequestID, results)
			}
		}
	}

	alphaFile := filepath.Join(checkout.Path, "alpha")
	writeTestFile(t, alphaFile, "fixture change\n")
	reviewCLIJointWriter(h, latest[0].RequestID)
	current := cliJSON[core.JointCheckReport](h, args...)
	if !current.ChecksPassed || current.ReadyForDecision || len(current.Writers) != 2 ||
		len(current.Writers[0].Results) != 1 || len(current.Writers[1].Results) != 1 {
		t.Fatalf("current individual review should allow both checks and leave the manual decision blocked: %+v", current)
	}
	writeTestFile(t, alphaFile, "change after review\n")
	stale := reportFor(args)
	if !strings.Contains(stale.Blocker, "review revision stale") || !strings.Contains(stale.Blocker, latest[0].RequestID) ||
		strings.Contains(stale.NextAction, "service") {
		t.Fatalf("stale individual review: %+v", stale)
	}
}

func TestCLIJointCheckCleansUpAfterClientDeath(t *testing.T) {
	h := inCodexThread(newSessionFixtureWithHandler(t, nil), deliveryOwnerSession)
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

func TestCLIJointReviewLosesReceiptAndReplaysAcrossReaders(t *testing.T) {
	h := inCodexThread(newSessionFixtureWithHandler(t, nil), deliveryOwnerSession)
	_, args, latest, individual := prepareCLIJointCheck(h, "test -f shared.txt")
	refs := gitInCheckout(h, h.repo, "show-ref")
	inspect := slices.Insert(slices.Clone(args), 1, "--submission-id", "pair")
	start := slices.Insert(slices.Clone(inspect), 1, "--reviewer-runtime", "codex")
	loseTargetedDelivery(t, h, start...)
	replayed := cliJSON[core.JointCheckReport](h, start...)
	if replayed.CombinedReview == nil || replayed.CombinedReview.ReviewerRequestID == individual.RequestID {
		t.Fatalf("no independent joint review: %+v", replayed)
	}
	id := replayed.CombinedReview.ReviewerRequestID
	loseTargetedDelivery(t, h, "wait", id)
	h.crash()
	h.startService()
	// Recovery can still be settling the writer runtime processes.
	for _, request := range latest {
		pollUntil(t, func() bool {
			return cliJSON[core.RequestChanges](h, "changes", request.RequestID).Acceptance.Ready
		})
	}
	reviewed := cliJSON[core.JointCheckReport](h, inspect...)
	if !reviewed.ChecksPassed || !reviewed.ReadyForDecision || reviewed.CombinedReview == nil || reviewed.CombinedReview.ReviewerRequestID != id || reviewed.Tree != replayed.Tree {
		t.Fatalf("lost review after restart: %+v", reviewed)
	}
	var selection []core.RequestChanges
	for _, receipt := range latest {
		selection = append(selection, cliJSON[core.RequestChanges](h, "changes", receipt.RequestID))
	}
	if !reviewed.MatchesJointReview(reviewed.Repository, selection) {
		t.Fatal("valid selection rejected")
	}
	bad := reviewed
	bad.Tree = "other"
	if bad.MatchesJointReview(reviewed.Repository, selection) {
		t.Fatal("accepted a different tree")
	}
	bad = reviewed
	bad.CombinedReview = reviewed.Writers[0].Review
	if bad.MatchesJointReview(reviewed.Repository, selection) {
		t.Fatal("accepted an individual review")
	}
	slices.Reverse(selection)
	if reviewed.MatchesJointReview(reviewed.Repository, selection) {
		t.Fatal("accepted a different selection")
	}
	first, second := startDeliveryWait(h), startDeliveryWait(h)
	a, b := <-first, <-second
	if a.bundle(t) != b.bundle(t) {
		t.Fatal("different delivery bundles for competing readers")
	}
	for _, delivery := range []deliveryOutput{a, b} {
		results := delivery.requests(t)
		for _, req := range append(latest, individual, testReceipt{WorkerID: reviewed.CombinedReview.ReviewerWorkerID, RequestID: id}) {
			if !slices.ContainsFunc(results, func(result testRequest) bool {
				return result.WorkerID == req.WorkerID && result.RequestID == req.RequestID && result.Status == "completed"
			}) {
				t.Fatalf("missing delivery for %s", req.RequestID)
			}
		}
		if len(results) != 6 {
			t.Fatalf("expected two initial writes, two follow-ups and two reviews: %+v", results)
		}
	}
	for range 2 {
		if ack := cliJSON[core.DeliveryAck](h, "ack", a.bundle(t)); ack.AckID != a.bundle(t) {
			t.Fatal("acknowledgment was not idempotent")
		}
	}
	if gitInCheckout(h, h.repo, "show-ref") != refs {
		t.Fatal("combined review changed source refs")
	}
}

func TestCLIJointReviewRefusesDifferentRepoAndMovedWriter(t *testing.T) {
	h := inCodexThread(newSessionFixtureWithHandler(t, nil), deliveryOwnerSession)
	token := rand.Text()
	check := `if test -f alpha && test -f beta; then touch "$TMPDIR/` + token + `"; while ! test -f "$TMPDIR/release"; do sleep 0.1; done; fi`
	_, args, latest, _ := prepareCLIJointCheck(h, check)
	request := slices.Insert(slices.Clone(args), 1, "--submission-id", "pair", "--reviewer-runtime", "codex")
	wrong := slices.Clone(request)
	wrong[slices.Index(wrong, h.repo)] = t.TempDir()
	if out, err := h.command(wrong...).CombinedOutput(); err == nil || !strings.Contains(string(out), "assigned source checkout") {
		t.Fatalf("unrelated directory accepted: %s %v", out, err)
	}
	run := func(kill bool) {
		cmd := h.command(request...)
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		var dir string
		pollUntil(t, func() bool {
			paths, err := filepath.Glob("/private/tmp/better-orchestrator-joint-*/tmp/" + token)
			if err != nil {
				t.Fatal(err)
			}
			if len(paths) != 1 {
				return false
			}
			dir = filepath.Dir(paths[0])
			return true
		})
		if kill {
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
		} else {
			tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), latest[1].WorkerID)
			gitInCheckout(h, tree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "New HEAD")
			writeTestFile(t, filepath.Join(dir, "release"), "")
		}
		if err := cmd.Wait(); err == nil || !kill && !strings.Contains(out.String(), "changed after selection") {
			t.Fatalf("unexpected result: %s %v", &out, err)
		}
		pollUntil(t, func() bool {
			_, err := os.Stat(filepath.Dir(dir))
			return errors.Is(err, os.ErrNotExist)
		})
	}
	run(true)
	run(false)
	// Closed reviewers can disappear from list. A new review would still
	// own a request and a delivery, even if its process had already exited.
	for _, w := range cliJSON[core.WorkerList](h, "list").Workers {
		if strings.HasPrefix(w.ReviewOf, "joint_") {
			t.Fatal("unexpected combined reviewer")
		}
	}
	if results := waitForDelivery(h); len(results) != 5 {
		t.Fatalf("expected only the original requests and individual review: %+v", results)
	}
}
