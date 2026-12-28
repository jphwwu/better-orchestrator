package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRequestAcceptanceRequiresReproducibleContent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                                 string
		hiddenMode, hiddenBytes, visible, staged, commitMode bool
		wantReady                                            bool
	}{
		{name: "ignored executable bit", hiddenMode: true},
		{name: "same size and timestamp", hiddenBytes: true},
		{name: "visible and hidden", visible: true, hiddenMode: true},
		{name: "unchanged", wantReady: true},
		{name: "committed executable bit", commitMode: true, wantReady: true},
		{name: "unstaged", visible: true},
		{name: "staged", staged: true},
		{name: "staged then unstaged", staged: true, visible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := initStartupTestRepository(t)
			commitTestFile(t, repo, "launch.sh", "#!/bin/sh\n", "Add launcher")
			commitTestFile(t, repo, "answer", "19\n", "Add answer")
			gitFixture(t, repo, "config", "core.filemode", "false")
			input := StartInput{Repository: repo, CheckCommands: []string{"make verify"}}
			if tc.visible || tc.staged {
				input.Commit = "never"
			}
			f := startCheckFixture(t, t.TempDir(), input, nil)
			git := func(args ...string) string { return gitFixture(t, f.checkout, args...) }
			if tc.hiddenMode || tc.commitMode {
				if err := os.Chmod(filepath.Join(f.checkout, "launch.sh"), 0755); err != nil {
					t.Fatal(err)
				}
				if tc.commitMode {
					git("update-index", "--chmod=+x", "launch.sh")
					git("commit", "-qm", "Make launcher executable")
				}
			}
			if tc.hiddenBytes {
				hideSameSizeEdit(t, f.checkout, "answer")
			}
			if tc.staged {
				f.edit("staged\n")
				git("add", "answer")
			}
			if tc.visible {
				f.edit("visible\n")
			}
			if !tc.visible && !tc.staged && git("status", "--porcelain") != "" {
				t.Fatal("fixture needs a clean Git status")
			}
			f.writer.reply <- "done"
			result := f.wait(f.receipt.RequestID)
			dirty := tc.visible || tc.staged || tc.hiddenMode || tc.hiddenBytes
			if result.Uncommitted == nil || *result.Uncommitted != dirty {
				t.Errorf("want uncommitted=%t, got %+v", dirty, result.RequestWorktreeOutcome)
			}
			headTree := git("rev-parse", "HEAD^{tree}")
			objects := git("cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
			refs := git("show-ref")
			index := filepath.Join(git("rev-parse", "--absolute-git-dir"), "index")
			if tc.visible && tc.hiddenMode {
				// Force stale stat data for the unchanged script bytes. Git
				// may otherwise refresh the index while displaying the diff.
				git("config", "diff.autoRefreshIndex", "true")
				old := time.Unix(1600000000, 0)
				if err := os.Chtimes(filepath.Join(f.checkout, "launch.sh"), old, old); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(index)
			if err != nil {
				t.Fatal(err)
			}
			for _, patch := range []bool{true, false} {
				c := inspectChanges(t, f.Service, f.receipt.RequestID, patch)
				if c.Transfer.HeadTree != headTree || c.Transfer.Tree == "" || (c.Transfer.Tree == headTree) != (!tc.visible && !tc.staged) {
					t.Errorf("transfer from %s: %+v", headTree, c.Transfer)
				}
				if tc.hiddenMode || tc.hiddenBytes {
					if c.Transfer.Match != "mismatch" || c.Transfer.Tree == c.Worktree.Revision.Tree || !strings.Contains(strings.Join(c.Acceptance.Blockers, " "), "checkout differs from HEAD and patches") {
						t.Errorf("missing transfer mismatch: %+v", c.Acceptance)
					}
				} else if c.Transfer.Match != "verified" || c.Transfer.Tree != c.Worktree.Revision.Tree {
					t.Errorf("transfer should reproduce the checkout: %+v", c.Transfer)
				} else if dirty && strings.Join(c.Acceptance.Blockers, " ") != "uncommitted changes" {
					t.Errorf("a fully displayed patch needs only a commit: %+v", c.Acceptance)
				}
				if c.Check == nil || c.Check.Status != checkPassed || c.Acceptance.CheckMatch != "verified" || c.Acceptance.Ready != tc.wantReady {
					t.Errorf("patch=%t: local check should pass, want ready=%t, got %+v", patch, tc.wantReady, c.Acceptance)
				}
				if strings.Contains(c.Worktree.Unstaged.Patch, "+visible") != (patch && tc.visible) || strings.Contains(c.Worktree.Staged.Patch, "+staged") != (patch && tc.staged) {
					t.Errorf("patch=%t: unexpected preview", patch)
				}
			}
			if tc.visible && tc.hiddenMode && git("config", "--get", "diff.autoRefreshIndex") != "true" {
				t.Fatal("inspection changed the repository's refresh policy")
			}
			after, err := os.ReadFile(index)
			if err != nil || string(before) != string(after) {
				t.Fatal("inspection changed the writer index", err)
			}
			if refs != git("show-ref") {
				t.Fatal("inspection changed writer refs")
			}
			if objects != git("cat-file", "--batch-all-objects", "--batch-check=%(objectname)") {
				t.Fatal("inspection changed the writer object database")
			}
		})
	}
}

func TestRequestTransferWithIncompleteEvidence(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, []string{"make verify"}, ReviewerOptions{}, nil)
	commitTestFile(t, f.checkout, "answer", "base\n", "Add answer")
	gitFixture(t, f.checkout, "update-index", "--assume-unchanged", "answer")
	f.writer.reply <- "Done."
	result := f.wait(f.receipt.RequestID)
	if result.Uncommitted != nil || result.WorktreeOutcome != "unknown" {
		t.Fatal("an unavailable tree must leave the uncommitted outcome unknown")
	}
	c := inspectChanges(t, f.Service, f.receipt.RequestID, true)
	if c.Acceptance.Ready || c.Transfer.Match != "unverified" {
		t.Fatalf("unchecked entry: %+v", c.Transfer)
	}

	gitFixture(t, f.checkout, "update-index", "--no-assume-unchanged", "answer")
	for _, content := range []string{"binary\x00bytes", strings.Repeat("x", maxPatchBytes), "invalid\xff"} {
		f.edit(content)
		for _, patch := range []bool{false, true} {
			c := inspectChanges(t, f.Service, f.receipt.RequestID, patch)
			if c.Acceptance.Ready || c.Transfer.HeadTree == "" || c.Transfer.Tree != "" || c.Transfer.Match != "unverified" {
				t.Errorf("incomplete preview (patch=%t): %+v", patch, c.Transfer)
			}
		}
	}
	f.edit("base\n")
	f.write("loose", "untracked contents")
	c = inspectChanges(t, f.Service, f.receipt.RequestID, true)
	if c.Acceptance.Ready || c.Transfer.Tree != c.Transfer.HeadTree || c.Transfer.Match != "mismatch" {
		t.Fatalf("untracked name does not transfer contents: %+v", c.Transfer)
	}
}

func TestRequestTransferAfterExplicitlyStagingNewFiles(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, []string{"make verify"}, ReviewerOptions{}, nil)
	f.writer.reply <- "Done."
	f.wait(f.receipt.RequestID)
	f.write("new", "added\n")
	if err := os.Symlink("new", filepath.Join(f.checkout, "link")); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, f.checkout, "add", "--", "new", "link")
	c := inspectChanges(t, f.Service, f.receipt.RequestID, true)
	if c.Transfer.Match != "verified" || c.Acceptance.Ready || len(c.Worktree.Untracked) != 0 ||
		!strings.Contains(c.Worktree.Staged.Patch, "+added") || !strings.Contains(c.Worktree.Staged.Patch, "+new") {
		t.Fatalf("staged text and link: %+v", c)
	}
	f.write("large", strings.Repeat("x", maxPatchBytes))
	gitFixture(t, f.checkout, "add", "--", "large")
	c = inspectChanges(t, f.Service, f.receipt.RequestID, true)
	if !c.Worktree.Staged.Truncated || c.Transfer.Match != "unverified" || c.Acceptance.Ready {
		t.Fatalf("truncated staged patch: %+v", c)
	}
}
