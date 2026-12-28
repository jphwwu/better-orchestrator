package integration

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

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
