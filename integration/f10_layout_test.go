package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const greetingFixtureTask = "Change the greeting in greet.py."
const greetingCheck = "grep Hello greet.py"

func commitGreetingFixture(dec *json.Decoder, enc *json.Encoder, turn string) error {
	if err := os.WriteFile("greet.py", []byte("print(\"Hi\")\n"), 0600); err != nil {
		return err
	}
	return commitFixtureFiles(dec, enc, turn, "greet.py", "Change-greeting")
}

func TestF10ShowsTheFailedCheckAndChangedFileBeforeRevisionEvidence(t *testing.T) {
	h := inCodexThread(newSessionFixture(t), deliveryOwnerSession)
	gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
	gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
	writeTestFile(t, filepath.Join(h.repo, "greet.py"), "print(\"Hello\")\n")
	gitInCheckout(h, h.repo, "add", "greet.py")
	gitInCheckout(h, h.repo, "commit", "-m", "Initial greeting")
	base := gitInCheckout(h, h.repo, "rev-parse", "HEAD")
	writer := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "writing",
		"--name", "Greeting writer", "--task", greetingFixtureTask, "--check", greetingCheck)
	waitForDeliveryWorkerReady(h, writer.WorkerID)
	changes := cliJSON[core.RequestChanges](h, "changes", writer.RequestID, "--patch")
	tree := changes.Worktree
	if changes.Acceptance.Ready || changes.Acceptance.CheckMatch != "verified" || changes.Check == nil ||
		changes.Check.Status != "failed" || len(changes.Check.Commands) != 1 || changes.Check.Commands[0].Command != greetingCheck ||
		changes.Check.Commands[0].ExitCode != 1 || !slices.Equal(tree.Committed.Files, []string{"greet.py"}) {
		t.Fatalf("unexpected greeting evidence: %+v", changes)
	}
	gitPatch := gitInCheckout(h, tree.Path, "diff", "--no-ext-diff", "--no-textconv", "--no-color", base, tree.Revision.Head, "--", "greet.py")
	if strings.TrimSpace(tree.Committed.Patch) != gitPatch || !strings.Contains(gitPatch, "+print(\"Hi\")") {
		t.Fatalf("changes --patch disagrees with Git:\n%s\n%s", tree.Committed.Patch, gitPatch)
	}

	const draft = "Keep this greeting draft"
	const patch = "+print(\"Hi\")"
	for _, size := range []struct {
		name       string
		rows, cols uint16
	}{
		{"110 by 30", 30, 110},
		{"120 by 30", 30, 120},
		{"146 by 38", 38, 146},
		{"80 by 24", 24, 80},
	} {
		t.Run(size.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(h.context, eventDeadline)
			defer cancel()
			fixture := *h
			fixture.t = t
			useFlatWorkerList(&fixture)
			main := openTerminalAt(&fixture, size.rows, size.cols)
			terminals := []*terminalOutput{main}
			if size.cols == 110 {
				// Open both before toggling the Inbox so two live readers
				// start from the main screen and can inspect concurrently.
				inbox := openTerminalAt(&fixture, size.rows, size.cols)
				inbox.expect(ctx, t, "F10 changes")
				inbox.typeKeys(t, "\x0c")
				inbox.expect(ctx, t, "WORKERS · all")
				terminals = append(terminals, inbox)
			}
			for _, terminal := range terminals {
				terminal.expect(ctx, t, "F10 changes")
				terminal.typeKeys(t, draft)
				terminal.expect(ctx, t, draft)
				start := len(terminal.contents())
				terminal.typeKeys(t, "\x1b[21~")
				for _, want := range []string{
					"Worktree changes · Greeting writer", "Acceptance · blocked", "Check failed (revision verified)",
					"Committed · \"greet.py\"", "✕ " + greetingCheck + " · exit 1",
					"Next · Inspect check details in status",
				} {
					terminal.expectAfter(ctx, t, start, want)
				}
				if size.cols == 110 {
					terminal.expectScreen(t, int(size.rows), int(size.cols), "file, failure and action together",
						screenHas("Acceptance · blocked", "Committed · \"greet.py\"", "✕ "+greetingCheck+" · exit 1",
							"Next · Inspect check details in status", "quest."))
				}
				if size.cols == 146 {
					terminal.expectAfter(ctx, t, start, patch)
				}
				if size.cols == 120 && !strings.Contains(terminal.contents()[start:], patch) {
					terminal.typeKeys(t, "\x04")
					terminal.expectAfter(ctx, t, start, patch)
				}
			}
			if size.cols == 110 {
				// Refresh two open readers after the checkout changes.
				writeTestFile(t, filepath.Join(tree.Path, "greet.py"), "print(\"Hello again\")\n")
				for _, terminal := range terminals {
					beforeRefresh := len(terminal.contents())
					terminal.typeKeys(t, "r")
					terminal.expectAfter(ctx, t, beforeRefresh, "Check failed (revision stale)")
				}
			}
			for i, terminal := range terminals {
				if size.cols == 146 {
					fullTree := "Checked tree " + changes.Check.Revision.Tree
					if !strings.Contains(terminal.contents(), fullTree) {
						terminal.typeKeys(t, "\x04")
						terminal.expect(ctx, t, fullTree)
					}
				}
				beforeEdit := len(terminal.contents())
				if size.cols == 80 {
					widePath := "wide-" + strings.Repeat("界", 28) + "-reachable.txt"
					writeTestFile(t, filepath.Join(tree.Path, widePath), "private contents\n")
					writeTestFile(t, filepath.Join(tree.Path, "loose.txt"), "also private\n")
					current := cliJSON[core.RequestChanges](&fixture, "changes", writer.RequestID, "--patch")
					if !slices.Equal(current.Worktree.Untracked, []string{"loose.txt", widePath}) ||
						current.Worktree.Unstaged.Patch != "" {
						t.Fatalf("unexpected names-only evidence: %+v", current.Worktree)
					}
					terminal.typeKeys(t, "r")
					for _, want := range []string{"Untracked · names only", `"loose.txt"`, "wide-界界", `-reachable.txt"`} {
						terminal.expectAfter(ctx, t, beforeEdit, want)
					}
				}
				back := len(terminal.contents())
				terminal.typeKeys(t, "\x1b")
				terminal.expectAfter(ctx, t, back, draft)
				if i == 1 {
					terminal.expectAfter(ctx, t, back, "WORKERS · all")
				}
				terminal.detach(ctx, t)
			}
			if size.cols == 110 {
				writeTestFile(t, filepath.Join(tree.Path, "greet.py"), "print(\"Hi\")\n")
			}
		})
	}
	status := cliJSON[core.CoordinatorRequest](h, "status", writer.RequestID)
	if status.ResultRead || !slices.ContainsFunc(listedWorkers(h), func(w listedWorker) bool {
		return w.ID == writer.WorkerID && w.LatestRequestID == writer.RequestID
	}) {
		t.Fatalf("F10 read the result or sent the draft: %+v", status)
	}
	requireDelivery(t, waitForDelivery(h), writer, "completed")
}
