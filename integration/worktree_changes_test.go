package integration

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestReaderChangesAcrossCLIAndMCPKeepDeliveryWithTheOwner(t *testing.T) {
	h := newSessionFixture(t)
	commitInitialFile(h)
	owner := inCodexThread(h, deliveryOwnerSession)
	other := inCodexThread(h, deliveryOtherSession)
	reader := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--name", "Inspect", "--task", independent)
	writer := cliJSON[testReceipt](other, "start", "--repo", h.repo, "--name", "Inspect", "--role", "writing", "--task", independent)
	waitForDeliveryWorkerReady(h, reader.WorkerID)
	waitForDeliveryWorkerReady(h, writer.WorkerID)
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), writer.WorkerID)
	writeTestFile(t, filepath.Join(tree.Path, "writer-only"), "change")

	cli := cliJSON[core.RequestChanges](owner, "changes", reader.RequestID, "--patch")
	session := connectMCP(other)
	mcp := mcpJSON[core.RequestChanges](other, session, "request_changes", map[string]any{"request_id": reader.RequestID, "patch": true})
	if !reflect.DeepEqual(cli, mcp) || cli.WorkerID != reader.WorkerID || cli.RequestID != reader.RequestID || cli.RequestStatus != "completed" ||
		!reflect.DeepEqual(cli.Worktree, core.WorktreeChanges{Unavailable: "No assigned worktree"}) || cli.Transfer.Match != "unverified" {
		t.Fatalf("reader inspection: %+v / %+v", cli, mcp)
	}
	a := cli.Acceptance
	if a.Ready || len(a.Blockers) != 1 || !strings.Contains(a.Blockers[0], "read-only") || !strings.Contains(a.Blockers[0], "no writer worktree") ||
		!strings.Contains(a.NextAction, "reply "+reader.RequestID) || !strings.Contains(a.NextAction, "status "+reader.RequestID) ||
		!strings.Contains(a.NextAction, "request_status with request_id "+reader.RequestID) {
		t.Fatalf("reader diagnosis: %+v", a)
	}

	gitInCheckout(h, h.repo, "worktree", "move", tree.Path, tree.Path+"-moved")
	missing := cliJSON[core.RequestChanges](other, "changes", writer.RequestID, "--patch")
	missingMCP := mcpJSON[core.RequestChanges](other, session, "request_changes", map[string]any{"request_id": writer.RequestID, "patch": true})
	if !reflect.DeepEqual(missing, missingMCP) || missing.WorkerID != writer.WorkerID || missing.Worktree.Path != tree.Path || missing.Acceptance.Ready ||
		!strings.Contains(missing.Worktree.Unavailable, "unavailable") || !strings.Contains(missing.Acceptance.NextAction, "assigned worktree") {
		t.Fatalf("missing writer checkout: %+v", missing)
	}
	requireDelivery(t, waitForDelivery(owner), reader, "completed")
	requireDelivery(t, waitForDelivery(other), writer, "completed")
}

func TestReviewWorkerChangesAndReturnToConversation(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	base := commitInitialFile(h)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--name", "Writer", "--task", "Prepare changes")
	other := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--name", "Reader", "--task", "Review the other worker")
	for _, receipt := range []testReceipt{worker, other} {
		if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
			t.Fatalf("request failed: %+v", result)
		}
	}

	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), worker.WorkerID)
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tree.Path, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("committed.txt", "committed content\n")
	gitInCheckout(h, tree.Path, "add", "committed.txt")
	gitInCheckout(h, tree.Path, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Worker change")
	write("staged.txt", "staged content\n")
	gitInCheckout(h, tree.Path, "add", "staged.txt")
	write("shared.txt", "unstaged content\n")
	write("untracked\nfile.txt", "untracked content\n")
	write(".gitattributes", "shared.txt filter=review-safety\n")
	marker := filepath.Join(filepath.Dir(h.repo), "filter-was-run")
	gitInCheckout(h, h.repo, "config", "filter.review-safety.clean", "touch "+shellPath(marker)+"; cat")
	gitInCheckout(h, h.repo, "config", "filter.review-safety.required", "true")

	index := readFile(t, filepath.Join(tree.GitDir, "index"))
	refs := gitInCheckout(h, h.repo, "show-ref")
	useFlatWorkerList(h)
	terminal := openTerminalAt(h, 42, 150)
	press := func(keys string, expected ...string) {
		t.Helper()
		checkpoint := len(terminal.contents())
		terminal.typeKeys(t, keys)
		ctx, cancel := context.WithTimeout(h.context, eventDeadline)
		defer cancel()
		for _, text := range expected {
			terminal.expectAfter(ctx, t, checkpoint, text)
		}
	}

	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	terminal.expect(ctx, t, "F10 changes")
	press("Can you explain the staged change?", "Can you explain the staged change?")
	press("\x1b[21~", "Worktree changes", tree.Path, tree.Branch, base, "Committed", "committed.txt", "Staged", "staged.txt",
		"Unstaged", "shared.txt", "Untracked", `"untracked\nfile.txt"`, "+committed content", "+staged content")
	press("\x04", "+unstaged content")
	press("\x1b[B", "Review the other worker")
	press("\x1b[21~", "No assigned worktree")
	press("\x1b", "Review the other worker")
	press("\x1b[A", "Can you explain the staged change?")
	press("\x0c", "WORKERS · all", "F10 changes")
	press("\x1b[21~", "Worktree changes · Writer", tree.Path, "+committed content", "+staged content")
	press("\x1b", "WORKERS · all", "Can you explain the staged change?")
	if got := cliJSON[core.CoordinatorRequest](h, "status", worker.RequestID); got.ResultRead {
		t.Fatal("opening changes marked the writer's result read")
	}
	if !slices.ContainsFunc(listedWorkers(h), func(w listedWorker) bool {
		return w.ID == worker.WorkerID && w.LatestRequestID == worker.RequestID
	}) {
		t.Fatal("opening changes sent the writer's draft")
	}
	press("\r", "User · completed")

	conversation := cliJSON[core.WorkerList](h, "list")
	for _, candidate := range conversation.Workers {
		switch candidate.ID {
		case worker.WorkerID:
			followup := cliJSON[core.Request](h, "status", candidate.LatestRequestID)
			if followup.Task != "Can you explain the staged change?" || followup.WorkerID != worker.WorkerID || followup.Sender != core.User {
				t.Errorf("follow-up was misrouted: %+v", followup)
			}
		case other.WorkerID:
			if candidate.LatestRequestID != other.RequestID {
				t.Errorf("another worker received a follow-up: %+v", candidate)
			}
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("review invoked a configured clean filter: %v", err)
	}
	if got := readFile(t, filepath.Join(tree.GitDir, "index")); got != index {
		t.Error("opening or closing review changed the index")
	}
	if got := gitInCheckout(h, h.repo, "show-ref"); got != refs {
		t.Errorf("opening or closing review changed branch refs: %s", got)
	}
	for name, want := range map[string]string{
		"committed.txt": "committed content\n", "staged.txt": "staged content\n",
		"shared.txt": "unstaged content\n", "untracked\nfile.txt": "untracked content\n",
	} {
		if got := readFile(t, filepath.Join(tree.Path, name)); got != want {
			t.Errorf("changing view edited %s: %q", name, got)
		}
	}
}

func TestReviewCleanAndUnavailableWorktreeWithRecordedTest(t *testing.T) {
	release := make(chan struct{})
	h := newHarness(t, writingModel(map[string]string{"Run the project tests": "make test"}, release))
	commitInitialFile(h)
	if err := os.WriteFile(filepath.Join(h.repo, "Makefile"), []byte("test:\n\t@printf 'fixture test passed\\n'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitInCheckout(h, h.repo, "add", "Makefile")
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add test fixture")
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Run the project tests")
	tree := waitForWritingCheckout(h, worker.WorkerID)
	close(release)
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("test request failed: %+v", result)
	}

	cli := cliJSON[core.RequestChanges](h, "changes", worker.RequestID, "--patch")
	shared := mcpJSON[core.RequestChanges](h, connectMCP(h), "request_changes", map[string]any{"request_id": worker.RequestID, "patch": true})
	if !reflect.DeepEqual(cli, shared) || cli.Worktree.Path != tree.Path || cli.Test == nil || cli.Test.Match != "verified" || cli.Test.Result != "passed" {
		t.Fatalf("shared CLI/MCP evidence: %+v / %+v", cli, shared)
	}

	terminal := openTerminal(h)
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	defer cancel()
	terminal.expect(ctx, t, "F10 changes")
	terminal.typeKeys(t, "\x1b[21~")
	for _, text := range []string{
		"Committed · none", "Staged · none", "Unstaged · none", "Untracked · none",
		"Latest test · Started", "Command make test", "Result passed (exit 0)", "Enter test source",
	} {
		terminal.expect(ctx, t, text)
	}
	terminal.typeKeys(t, "\r")
	terminal.expect(ctx, t, "fixture test passed")
	terminal.expect(ctx, t, "Result ran (exit 0)")

	gitInCheckout(h, h.repo, "worktree", "move", tree.Path, tree.Path+"-moved")
	terminal.typeKeys(t, "\x1b[21~")
	terminal.expect(ctx, t, "Worktree changes unavailable")
	terminal.expect(ctx, t, tree.BaseCommit)
}

func TestReviewReportsDirtySubmoduleWithUnchangedGitlink(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	commitInitialFile(h)
	write := func(t *testing.T, path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	source := t.TempDir()
	gitInCheckout(h, source, "init", "--quiet")
	write(t, filepath.Join(source, "payload.txt"), "Original\n")
	write(t, filepath.Join(source, ".gitattributes"), "payload.txt filter=review-submodule\n")
	gitInCheckout(h, source, "add", "payload.txt", ".gitattributes")
	gitInCheckout(h, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Submodule contents")
	path := "modules/example"
	gitInCheckout(h, h.repo, "-c", "protocol.file.allow=always", "submodule", "add", source, path)
	gitInCheckout(h, h.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Add submodule")

	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--task", "Review submodule")
	if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("request failed: %+v", result)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), worker.WorkerID)
	gitInCheckout(h, tree.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	gitInCheckout(h, tree.Path, "config", "submodule."+path+".ignore", "all")
	submodule := filepath.Join(tree.Path, path)
	gitInCheckout(h, submodule, "config", "filter.review-submodule.required", "true")
	gitInCheckout(h, submodule, "config", "status.showUntrackedFiles", "no")
	indexPath := gitInCheckout(h, submodule, "rev-parse", "--path-format=absolute", "--git-path", "index")
	index := readFile(t, indexPath)

	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", h.stateDir)
	client, err := local.UserClient()
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ name, filename, contents string }{
		{"tracked edit", "payload.txt", "Modified submodule content\n"},
		{"untracked file", "scratch.txt", "Untracked submodule content\n"},
	} {
		t.Run(change.name, func(t *testing.T) {
			write(t, filepath.Join(submodule, change.filename), change.contents)
			if change.filename == "payload.txt" {
				t.Cleanup(func() { write(t, filepath.Join(submodule, "payload.txt"), "Original\n") })
			}

			changes, err := client.WorktreeChanges(h.context, worker.WorkerID)
			if err != nil || changes.Unavailable != "" {
				t.Fatalf("review unavailable: %v %s", err, changes.Unavailable)
			}
			if !slices.Equal(changes.Unstaged.Files, []string{path}) || !strings.Contains(changes.Unstaged.Patch, `Submodule "modules/example" has local changes`) {
				t.Errorf("review omitted dirty submodule: %+v", changes.Unstaged)
			}
			if len(changes.Committed.Files)+len(changes.Staged.Files) != 0 {
				t.Errorf("unchanged gitlink appeared as a commit or staged change: %+v", changes)
			}
			if got := readFile(t, indexPath); got != index {
				t.Error("review updated the submodule index")
			}
		})
	}

	t.Run("replaced by symlink", func(t *testing.T) {
		if err := os.Rename(submodule, filepath.Join(filepath.Dir(h.repo), "moved-submodule")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), submodule); err != nil {
			t.Fatal(err)
		}

		changes, err := client.WorktreeChanges(h.context, worker.WorkerID)
		if err != nil || changes.Unavailable != "" {
			t.Fatalf("review unavailable: %v %s", err, changes.Unavailable)
		}
		if !slices.Equal(changes.Unstaged.Files, []string{path}) || !strings.Contains(changes.Unstaged.Patch, "new file mode 120000") {
			t.Errorf("review omitted replaced submodule: %+v", changes.Unstaged)
		}
	})
}
