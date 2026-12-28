package integration

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestRequestChangesDistinguishUntrackedNamesFromPatches(t *testing.T) {
	h := newSessionFixture(t)
	commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	other := inCodexThread(h, deliveryOtherSession)
	writer := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing", "--task", independent)
	waitForDeliveryWorkerReady(h, writer.WorkerID)
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), writer.WorkerID)
	session := connectMCP(other)
	const text = "private text\n"
	const binary = "private binary\x00"
	const target = "../private target"
	writeTestFile(t, filepath.Join(tree.Path, "new.txt"), text)
	writeTestFile(t, filepath.Join(tree.Path, "new.bin"), binary)
	link := filepath.Join(tree.Path, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(tree.GitDir, "index")
	inspect := func() core.RequestChanges {
		t.Helper()
		before := readFile(t, index)
		cli := cliJSON[core.RequestChanges](owner, "changes", writer.RequestID, "--patch")
		mcp := mcpJSON[core.RequestChanges](other, session, "request_changes", map[string]any{"request_id": writer.RequestID, "patch": true})
		if !reflect.DeepEqual(cli, mcp) || cli.Acceptance.Ready {
			t.Fatalf("CLI and MCP: %+v / %+v", cli, mcp)
		}
		if readFile(t, index) != before || readFile(t, filepath.Join(tree.Path, "new.txt")) != text ||
			readFile(t, filepath.Join(tree.Path, "new.bin")) != binary {
			t.Fatal("inspection edited the index or files")
		}
		if got, err := os.Readlink(link); err != nil || got != target {
			t.Fatalf("inspection changed the symlink: %q, %v", got, err)
		}
		return cli
	}
	loose := inspect()
	const reason = "Untracked files appear by name only. The patches omit their contents."
	if !slices.Equal(loose.Worktree.Untracked, []string{"link", "new.bin", "new.txt"}) ||
		loose.Worktree.Committed.Patch+loose.Worktree.Staged.Patch+loose.Worktree.Unstaged.Patch != "" ||
		loose.Transfer.Match != "mismatch" || !slices.Contains(loose.Acceptance.Blockers, reason) ||
		!strings.Contains(loose.Acceptance.NextAction, "locally") || !strings.Contains(loose.Acceptance.NextAction, "without following") {
		t.Fatalf("missing untracked diagnosis: %+v", loose)
	}
	// A reader that omits the patch still gets the same advice.
	old := cliJSON[struct {
		Acceptance core.Acceptance `json:"acceptance"`
	}](owner, "changes", writer.RequestID)
	if !reflect.DeepEqual(old.Acceptance, loose.Acceptance) {
		t.Fatalf("older reader: %+v", old)
	}
	before := readFile(t, index)
	terminal := openTerminalAt(h, 48, 210)
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	terminal.expect(ctx, t, "F10 changes")
	terminal.typeKeys(t, "\x1b[21~")
	for _, line := range []string{"Acceptance · blocked", reason, loose.Acceptance.NextAction, "Untracked · names only", "new.bin", "new.txt", "link"} {
		terminal.expect(ctx, t, line)
	}
	terminal.detach(ctx, t)
	if strings.Contains(terminal.contents(), "private ") || readFile(t, index) != before {
		t.Fatal("F10 disclosed content or edited the index")
	}
	gitInCheckout(h, tree.Path, "add", "--", "new.txt")
	partial := inspect()
	if !strings.Contains(partial.Worktree.Staged.Patch, "+"+text) || !slices.Equal(partial.Worktree.Untracked, []string{"link", "new.bin"}) ||
		!slices.Contains(partial.Acceptance.Blockers, reason) || partial.Transfer.Match != "mismatch" {
		t.Fatalf("partial staging: %+v", partial)
	}
	gitInCheckout(h, tree.Path, "add", "--", "link", "new.bin")
	staged := inspect()
	if len(staged.Worktree.Untracked) != 0 || slices.Contains(staged.Acceptance.Blockers, reason) ||
		!strings.Contains(staged.Worktree.Staged.Patch, "+"+target) || strings.Contains(staged.Worktree.Staged.Patch, "private binary") ||
		staged.Transfer.Match != "unverified" {
		t.Fatalf("staging cannot prove binary transfer: %+v", staged)
	}
	requireDelivery(t, waitForDelivery(owner), writer, "completed")
}

func TestRequestAcceptanceShowsLocalPassAndMissingModeAcrossCLISharedMCPAndF10(t *testing.T) {
	var calls atomic.Int32
	h := newHarness(t, checkProvider(t, []checkStep{
		{"Make launcher executable", "chmod +x launch.sh", ""},
		{"step-1", "", "Done."},
	}, &calls))
	writeTestFile(t, filepath.Join(h.repo, "launch.sh"), "#!/bin/sh\n")
	gitInCheckout(h, h.repo, "add", "--chmod=-x", "launch.sh")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add launcher")
	gitInCheckout(h, h.repo, "config", "core.filemode", "false")
	head := gitInCheckout(h, h.repo, "rev-parse", "HEAD")
	tree := gitInCheckout(h, h.repo, "rev-parse", "HEAD^{tree}")
	h = inCodexThread(h, deliveryOwnerSession)
	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Make launcher executable", "--check", "test -x launch.sh")
	result := cliJSON[core.Request](h, "wait", writer.RequestID)
	if result.Status != "completed" || result.Check == nil || result.Check.Status != "passed" ||
		result.Uncommitted == nil || !*result.Uncommitted || result.Commits == nil || *result.Commits != 0 {
		t.Fatalf("local check or outcome: %+v %+v", result.Check, result.RequestWorktreeOutcome)
	}
	cli := cliJSON[core.RequestChanges](h, "changes", writer.RequestID, "--patch")
	mcp := mcpJSON[core.RequestChanges](h, connectMCP(h), "request_changes", map[string]any{"request_id": writer.RequestID, "patch": true})
	if !reflect.DeepEqual(cli, mcp) || cli.Worktree.Revision.Head != head || cli.Worktree.Revision.Changes != "" ||
		cli.Worktree.Committed.Patch+cli.Worktree.Staged.Patch+cli.Worktree.Unstaged.Patch != "" ||
		cli.Transfer.HeadTree != tree || cli.Transfer.Tree != tree || cli.Transfer.Match != "mismatch" ||
		cli.Check == nil || cli.Check.Revision.Tree == tree || len(cli.Check.Revision.Tree) < 12 ||
		cli.Acceptance.Ready || cli.Acceptance.CheckMatch != "verified" || !strings.Contains(cli.Acceptance.NextAction, "executable") {
		t.Fatalf("transfer: %+v, acceptance: %+v", cli.Transfer, cli.Acceptance)
	}

	// An older client knows only the acceptance fields and omits --patch.
	type olderChanges struct {
		Acceptance core.Acceptance `json:"acceptance"`
	}
	old := cliJSON[olderChanges](h, "changes", writer.RequestID)
	if !reflect.DeepEqual(old.Acceptance, cli.Acceptance) {
		t.Fatalf("older reader lost the blocker: %+v", old.Acceptance)
	}

	terminal := openTerminalAt(h, 48, 210)
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	terminal.expect(ctx, t, "F10 changes")
	terminal.typeKeys(t, "\x1b[21~")
	for _, text := range []string{"Acceptance · blocked", "Check passed (revision verified)",
		"Checked HEAD " + head[:12] + " tree " + cli.Check.Revision.Tree[:12],
		"Transfer · mismatch · HEAD tree " + tree[:12] + " · HEAD + patches tree " + tree[:12],
		"checkout differs from HEAD and patches", cli.Acceptance.NextAction} {
		terminal.expect(ctx, t, text)
	}
	terminal.detach(ctx, t)
	if calls.Load() != 2 {
		t.Fatal("inspection started another turn")
	}
}
