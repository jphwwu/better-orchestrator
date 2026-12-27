package integration

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const misleadingPass = "PASS. Tests passed and review clean."

func TestRequestAcceptanceAcrossCLISharedMCPAndF10(t *testing.T) {
	untracked := func(h *harness, path string) {
		writeTestFile(h.t, filepath.Join(path, "unexpected"), "new")
	}
	indexOnly := func(h *harness, path string) {
		file := filepath.Join(path, "shared.txt")
		before := readFile(h.t, file)
		writeTestFile(h.t, file, "staged")
		gitInCheckout(h, path, "add", "shared.txt")
		writeTestFile(h.t, file, before)
	}
	for _, tc := range []struct {
		name, check string
		review      bool
		sameContent bool
		edit        func(*harness, string)
		record      func(*core.CheckRun) *core.CheckRun
		want        []string
	}{
		{name: "missing", want: []string{"no check configured"}},
		{name: "missing result", check: "true", record: func(*core.CheckRun) *core.CheckRun {
			return nil
		}, want: []string{"check missing"}},
		{name: "failed", check: "exit 1", want: []string{"check failed"}},
		{name: "skipped", check: "true", record: func(*core.CheckRun) *core.CheckRun {
			return &core.CheckRun{Status: "skipped", Error: "correction pending"}
		}, want: []string{"check skipped"}},
		{name: "unavailable", check: "true", record: func(*core.CheckRun) *core.CheckRun {
			return &core.CheckRun{Status: "error", Error: "sandbox unavailable"}
		}, want: []string{"check error"}},
		{name: "missing checked tree", check: "true", record: func(c *core.CheckRun) *core.CheckRun {
			c.Revision.Tree = ""
			return c
		}, want: []string{"check revision unverified"}},
		{name: "unavailable current tree", check: "true", edit: func(h *harness, path string) {
			gitInCheckout(h, path, "update-index", "--assume-unchanged", "shared.txt")
		}, want: []string{"finished revision unverified", "check revision unverified"}},
		{name: "changed HEAD", check: "true", edit: moveAcceptanceHead, sameContent: true, want: []string{"finished revision stale", "check revision stale"}},
		{name: "changed index", check: "true", edit: indexOnly, sameContent: true, want: []string{"uncommitted changes", "check revision stale"}},
		{name: "review missing", check: "true", review: true, want: []string{"review missing"}},
		{name: "untracked", check: "true", edit: untracked, want: []string{"uncommitted changes", "check revision stale"}},
		{name: "overlap", check: "exit 1", review: true, edit: untracked, want: []string{"uncommitted changes", "check failed", "review missing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			steps := []checkStep{{"Inspect this project", "", misleadingPass}}
			h := newHarness(t, checkProvider(t, steps, &calls))
			commitInitialFile(h)
			h = inCodexThread(h, deliveryOwnerSession)
			args := []string{"start", "--repo", h.repo, "--role", "writing", "--task", "Inspect this project"}
			if tc.check != "" {
				args = append(args, "--check", tc.check)
			}
			if tc.review {
				args = append(args, "--reviewer-runtime", "codex")
			}
			writer := cliJSON[testReceipt](h, args...)
			got := cliJSON[core.Request](h, "wait", writer.RequestID)
			if got.Status != "completed" || !strings.Contains(got.Reply, "PASS") {
				t.Fatalf("writer: %+v", got)
			}
			if tc.record != nil {
				// Restore the same completed turn with incomplete or unavailable
				// check evidence without depending on a host sandbox failure.
				if got.Check == nil || got.Check.Status != "passed" || got.Check.Revision.Tree == "" {
					t.Fatalf("original check: %+v", got.Check)
				}
				data, err := json.Marshal(tc.record(got.Check))
				if err != nil {
					t.Fatal(err)
				}
				h.crash()
				editHistorySection(t, filepath.Join(h.stateDir, writer.RequestID+".json"), "request", func(fields map[string]json.RawMessage) {
					fields["check"] = data
				})
				h.startService()
				waitForWriterInspection(h, writer.RequestID)
			}
			if tc.edit != nil {
				tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), writer.WorkerID)
				tc.edit(h, tree.Path)
			}
			gotChanges := assertBlockedAcceptance(h, writer, tc.want...)
			if tc.sameContent && gotChanges.FinishMatch != "verified" {
				t.Fatalf("expected unchanged file content despite HEAD or index change: %+v", gotChanges)
			}
			if calls.Load() != 1 {
				t.Fatal("inspection started another turn")
			}
		})
	}
}

func TestRequestAcceptanceAcrossCLISharedMCPAndF10AfterFollowUp(t *testing.T) {
	var calls atomic.Int32
	steps := []checkStep{
		{"Implement the answer", "printf 41 > shared.txt", ""},
		{"step-1", "", misleadingPass},
		{"Check the fix", "", misleadingPass},
		{"Independently review", "", `{"verdict":"clean"}`},
	}
	h := newHarness(t, checkProvider(t, steps, &calls, "grep -qx 42 shared.txt"))
	commitInitialFile(h)
	h = inCodexThread(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Implement the answer",
		"--check", "grep -qx 42 shared.txt", "--reviewer-runtime", "codex")
	failed := cliJSON[checkedRequest](h, "wait", first.RequestID)
	if failed.Check == nil || failed.Check.Status != "failed" || failed.Review != nil {
		t.Fatalf("expected a failed check before review: %+v", failed)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), first.WorkerID)
	writeTestFile(t, filepath.Join(tree.Path, "shared.txt"), "42\n")
	gitInCheckout(h, tree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-am", "Fix answer")
	next := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", "Check the fix")
	fixed := cliJSON[checkedRequest](h, "wait", next.RequestID)
	if fixed.Reply != misleadingPass || fixed.Check == nil || fixed.Check.Status != "passed" || fixed.Review != nil {
		t.Fatalf("follow-up: %+v", fixed)
	}
	assertBlockedAcceptance(h, next, "review missing")

	reviewer := cliJSON[testReceipt](h, "review", next.RequestID, "--reviewer-runtime", "codex")
	cliJSON[checkedRequest](h, "wait", reviewer.RequestID)
	verified := cliJSON[core.RequestChanges](h, "changes", next.RequestID)
	if !verified.Acceptance.Ready || !verified.Acceptance.ReviewVerified {
		t.Fatalf("review of checked revision: %+v", verified)
	}
	writeTestFile(t, filepath.Join(tree.Path, "shared.txt"), "43\n")
	gitInCheckout(h, tree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-am", "Change after review")
	stale := assertBlockedAcceptance(h, next, "check revision stale", "review revision stale or unverified")
	if stale.Review == nil || stale.Review.Status != "clean" || stale.ReviewMatch != "stale" || stale.Acceptance.ReviewVerified || calls.Load() != int32(len(steps)) {
		t.Fatalf("changed content after review: %+v after %d turns", stale, calls.Load())
	}
}

func moveAcceptanceHead(h *harness, path string) {
	h.t.Helper()
	gitInCheckout(h, path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "Move HEAD")
}

func assertBlockedAcceptance(h *harness, writer testReceipt, want ...string) core.RequestChanges {
	t := h.t
	t.Helper()
	cli := cliJSON[core.RequestChanges](h, "changes", writer.RequestID)
	mcp := mcpJSON[core.RequestChanges](h, connectMCP(h), "request_changes", map[string]any{"request_id": writer.RequestID})
	if !reflect.DeepEqual(cli, mcp) || cli.RequestID != writer.RequestID || cli.RequestStatus != "completed" || cli.Acceptance.Ready || cli.Acceptance.NextAction == "" || cli.Test != nil {
		t.Fatalf("CLI and MCP: %+v / %+v", cli, mcp)
	}
	terminal := openTerminalAt(h, 48, 210)
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	terminal.expect(ctx, t, "F10 changes")
	terminal.typeKeys(t, "\x1b[21~")
	terminal.expect(ctx, t, "Acceptance · blocked · Request "+writer.RequestID+" · completed")
	current := cli.Worktree.Revision
	if len(current.Head) < 12 {
		t.Fatalf("missing current revision: %+v", current)
	}
	tree := current.Tree[:min(len(current.Tree), 12)]
	if current.TreeUnavailable {
		tree = "unavailable"
	}
	terminal.expect(ctx, t, "Current HEAD "+current.Head[:12]+" tree "+tree)
	terminal.expect(ctx, t, cli.Acceptance.NextAction)
	for _, text := range want {
		if !slices.Contains(cli.Acceptance.Blockers, text) {
			t.Fatalf("missing %q: %+v", text, cli.Acceptance)
		}
		terminal.expect(ctx, t, text)
	}
	if cli.Check != nil {
		terminal.expect(ctx, t, "Check "+cli.Check.Status+" (revision "+cli.Acceptance.CheckMatch+")")
		if cli.Check.Error != "" {
			terminal.expect(ctx, t, cli.Check.Error)
		}
	} else {
		terminal.expect(ctx, t, "Check missing")
	}
	if slices.Contains(want, "review missing") {
		terminal.expect(ctx, t, "Review missing")
	}
	if cli.Review != nil {
		terminal.expect(ctx, t, "Review clean (unverified)")
		terminal.expect(ctx, t, "Reviewer "+cli.Review.ReviewerWorkerID)
	}
	if slices.Contains(want, "uncommitted changes") {
		if slices.Contains(cli.Worktree.Untracked, "unexpected") {
			terminal.expect(ctx, t, "unexpected")
		} else if slices.Contains(cli.Worktree.Staged.Files, "shared.txt") {
			terminal.expect(ctx, t, "shared.txt")
		} else {
			t.Fatalf("missing changed files: %+v", cli.Worktree)
		}
	}
	if strings.Contains(terminal.contents(), "Acceptance · ready") {
		t.Fatal("misleading reply promoted")
	}
	terminal.detach(ctx, t)
	return cli
}

// A live socket can precede this writer's background recovery. Compare the
// three surfaces only after the actual worktree has cleared its hold.
func waitForWriterInspection(h *harness, id string) {
	h.t.Helper()
	pollUntil(h.t, func() bool {
		status := cliJSON[core.CoordinatorRequest](h, "status", id)
		return status.WorktreeRecovery != nil && status.WorktreeRecovery.Hold == ""
	})
}
