package integration

import (
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestDirectCLIWriterCanBeArchivedFromTheTUIAfterRefusedClose(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), "")
	head := commitInitialFile(h)
	started := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing", "--commit", "never", "--task", independent)
	finished := cliJSON[core.Request](h, "wait", started.RequestID)
	if finished.Status != "completed" || finished.Reply == "" {
		t.Fatalf("writer did not finish: %+v", finished)
	}
	tree := findWritingCheckout(t, cliJSON[listedWorktrees](h, "list"), started.WorkerID)
	notes := filepath.Join(tree.Path, "notes.txt")
	const contents = "Unsaved in Git.\n"
	writeTestFile(t, notes, contents)
	worktrees := gitInCheckout(h, h.repo, "worktree", "list", "--porcelain")
	checkCheckout := func() {
		t.Helper()
		if readFile(t, notes) != contents ||
			gitInCheckout(h, tree.Path, "status", "--porcelain") != "?? notes.txt" ||
			gitInCheckout(h, h.repo, "rev-parse", "refs/heads/"+tree.Branch) != head ||
			gitInCheckout(h, h.repo, "worktree", "list", "--porcelain") != worktrees {
			t.Fatal("the writer's changes, branch, or worktree registration changed")
		}
	}

	before := cliJSON[core.WorkerList](h, "list", "--all")
	var callers sync.WaitGroup
	for _, caller := range []*harness{h, inCodexThread(h, deliveryOtherSession)} {
		callers.Go(func() {
			stdout, stderr, err := cliOutput(caller, "close", started.WorkerID, "--wait")
			var exit *exec.ExitError
			if stdout != "" || !errors.As(err, &exit) || exit.ExitCode() != 1 ||
				!strings.Contains(stderr, "worker close refused: worker has no owning conversation") ||
				!strings.Contains(stderr, "better-orchestrator tui, select the worker, press F1, and confirm with Enter") ||
				strings.Contains(stderr, "claim") {
				t.Errorf("close refusal: stdout %q, stderr %q, exit %v", stdout, stderr, err)
			}
		})
	}
	callers.Wait()
	if after := cliJSON[core.WorkerList](h, "list", "--all"); !reflect.DeepEqual(before, after) {
		t.Fatalf("refused closes changed the worker: before %+v, after %+v", before, after)
	}
	checkCheckout()

	terminal := openTerminal(h)
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, closeWorkerKey)
	terminal.expect(h.context, t, "Confirm close")
	afterPrompt := len(terminal.contents())
	terminal.typeKeys(t, "\x1b")
	terminal.expectAfter(h.context, t, afterPrompt, "Message this worker")
	if status := cliJSON[core.RequestStatus](h, "status", started.RequestID); status.WorkerClosed {
		t.Fatalf("dismissing the dialog closed the worker: %+v", status)
	}
	checkCheckout()

	afterDismissal := len(terminal.contents())
	terminal.typeKeys(t, closeWorkerKey)
	terminal.expectAfter(h.context, t, afterDismissal, "Enter close worker")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Worktree kept")
	checkCheckout()

	terminal.typeKeys(t, "\x19") // Ctrl+Y
	terminal.expect(h.context, t, "Worker archive")
	terminal.expect(h.context, t, "Enter open")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Archived conversation")
	terminal.expect(h.context, t, "Closed by the user")
	terminal.expect(h.context, t, finished.Reply)
}
