package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Acceptance (ticket 94): an explicit close removes the worktree and branch of
// a writer with commits only once refs/remotes/origin/main provably holds the
// work, by ancestry or an unambiguous squash. A local merge is not enough. Any
// doubt keeps both and says why.

const mergedFileLines = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"

// initMergedRepository has a tracked file, a .gitignore and origin/main at HEAD.
func initMergedRepository(t *testing.T) string {
	t.Helper()
	repo := initStartupTestRepository(t)
	writeAndCommit(t, repo, ".gitignore", "*.log\n")
	writeAndCommit(t, repo, "list.txt", mergedFileLines)
	publish(t, repo, "HEAD")

	return repo
}

// publish stands in for a push and fetch: it moves refs/remotes/origin/main.
func publish(t *testing.T, repo, commit string) {
	t.Helper()
	closeGit(t, repo, "update-ref", "refs/remotes/origin/main", commit)
}

func writeAndCommit(t *testing.T, checkout, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(checkout, name), []byte(content), 0o600); err != nil {
		t.Error(err)
	}
	closeGit(t, checkout, "add", "--", name)
	closeGit(t, checkout, "commit", "-qm", "Change "+name)
}

// twoCommits is the work of a writer: a new file and a changed line.
func twoCommits(t *testing.T, checkout string) {
	writeAndCommit(t, checkout, "feature.txt", "feature\n")
	writeAndCommit(t, checkout, "list.txt", strings.Replace(mergedFileLines, "two", "TWO", 1))
}

func squashAndPublish(t *testing.T, repo, branch string) {
	t.Helper()
	closeGit(t, repo, "merge", "-q", "--squash", branch)
	// --no-edit keeps Git's own squash message, which lists the commits.
	closeGit(t, repo, "commit", "-q", "--no-edit")
	publish(t, repo, "HEAD")
}

// claimSquash adds a commit whose message claims a squash of branch without
// taking its changes, so that the content check alone has to refuse.
func claimSquash(t *testing.T, repo, branch string) {
	t.Helper()
	closeGit(t, repo, "commit", "-q", "--allow-empty", "-m",
		"Squashed commit of the following:\n\ncommit "+closeGit(t, repo, "rev-parse", branch))
}

func requireMergedRemoval(t *testing.T, worker Worker, result CloseResult) {
	t.Helper()
	if !result.WorktreeRemoved || !result.BranchRemoved || result.WorktreeKept != "" ||
		!strings.Contains(result.Message, "Removed its merged worktree "+worker.Worktree.Path) {
		t.Fatalf("result = %+v, want the merged worktree and branch removed", result)
	}
	if _, err := os.Lstat(worker.Worktree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worktree remains: %v", err)
	}
	if branchExists(t, worker.Repository, worker.Worktree.Branch) {
		t.Fatal("the branch remains")
	}
}

func TestCloseRemovesAWriterWhoseCommitsOriginMainHolds(t *testing.T) {
	t.Parallel()
	for name, merge := range map[string]func(t *testing.T, repo, branch string){
		"fast-forward": func(t *testing.T, repo, branch string) {
			closeGit(t, repo, "merge", "-q", "--ff-only", branch)
			publish(t, repo, "HEAD")
		},
		"fast-forward seen only by origin/main": func(t *testing.T, repo, branch string) {
			publish(t, repo, branch)
		},
		"merge commit": func(t *testing.T, repo, branch string) {
			closeGit(t, repo, "merge", "-q", "--no-ff", "-m", "Merge", branch)
			publish(t, repo, "HEAD")
		},
		"squash": squashAndPublish,
		"squash after other work, also in the same file": func(t *testing.T, repo, branch string) {
			writeAndCommit(t, repo, "list.txt", strings.Replace(mergedFileLines, "nine", "NINE", 1))
			squashAndPublish(t, repo, branch)
			writeAndCommit(t, repo, "other.txt", "other\n")
			publish(t, repo, "HEAD")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := initMergedRepository(t)
			service, worker := startFinishedWriter(t, repo, twoCommits)
			merge(t, repo, worker.Worktree.Branch)

			requireMergedRemoval(t, worker, closeWriterFor(t, service, worker))
		})
	}
}

// Acceptance: a writer on base X, whose two commits were squashed into X, goes
// once X is in origin/main, and stays while only X has them.
func TestCloseOfAWriterOnAnIntegrationBranchNeedsOriginMain(t *testing.T) {
	t.Parallel()
	repo := initMergedRepository(t)
	closeGit(t, repo, "checkout", "-q", "-b", "integration")
	writeAndCommit(t, repo, "base.txt", "integration work\n")
	service, worker := startFinishedWriter(t, repo, twoCommits)
	closeGit(t, repo, "merge", "-q", "--squash", worker.Worktree.Branch)
	closeGit(t, repo, "commit", "-q", "--no-edit")

	requireWorktreeKept(t, service, worker, closeWriterFor(t, service, worker), "origin/main")

	publish(t, repo, "integration")
	requireMergedRemoval(t, worker, closeWriterFor(t, service, worker))
}

func TestCloseKeepsCommitsThatOriginMainDoesNotProvablyHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		work   func(t *testing.T, checkout string)
		merge  func(t *testing.T, repo, branch string)
		reason string
	}{
		{"merged only locally", twoCommits, func(t *testing.T, repo, branch string) {
			closeGit(t, repo, "merge", "-q", "--ff-only", branch)
		}, "not merged into origin/main"},
		{"no origin/main", twoCommits, func(t *testing.T, repo, branch string) {
			closeGit(t, repo, "merge", "-q", "--ff-only", branch)
			closeGit(t, repo, "update-ref", "-d", "refs/remotes/origin/main")
		}, "refs/remotes/origin/main does not exist"},
		{"origin/main points to a local branch", twoCommits, func(t *testing.T, repo, branch string) {
			closeGit(t, repo, "merge", "-q", "--ff-only", branch)
			closeGit(t, repo, "symbolic-ref", "refs/remotes/origin/main", closeGit(t, repo, "symbolic-ref", "HEAD"))
		}, "symbolic ref"},
		{"only part squashed", twoCommits, func(t *testing.T, repo, _ string) {
			writeAndCommit(t, repo, "feature.txt", "feature\n")
			publish(t, repo, "HEAD")
		}, "not merged into origin/main"},
		{"the same changes made independently", twoCommits, func(t *testing.T, repo, _ string) {
			twoCommits(t, repo)
			// Another message, so that these are not the very same commits.
			closeGit(t, repo, "commit", "-q", "--amend", "-m", "Made independently")
			publish(t, repo, "HEAD")
		}, "names the branch tip"},
		{"squash with another message", twoCommits, func(t *testing.T, repo, branch string) {
			closeGit(t, repo, "merge", "-q", "--squash", branch)
			closeGit(t, repo, "commit", "-qm", "Squash")
			publish(t, repo, "HEAD")
		}, "names the branch tip"},
		{"squash reverted", twoCommits, func(t *testing.T, repo, branch string) {
			squashAndPublish(t, repo, branch)
			closeGit(t, repo, "revert", "--no-edit", "HEAD")
			publish(t, repo, "HEAD")
		}, "not merged into origin/main"},
		{"net-zero work", func(t *testing.T, checkout string) {
			writeAndCommit(t, checkout, "feature.txt", "feature\n")
			closeGit(t, checkout, "revert", "--no-edit", "HEAD")
		}, func(t *testing.T, repo, _ string) {
			writeAndCommit(t, repo, "other.txt", "other\n")
			publish(t, repo, "HEAD")
		}, "no net change"},
		{"unrelated history with the same files", twoCommits, func(t *testing.T, repo, branch string) {
			publish(t, repo, closeGit(t, repo, "commit-tree", "-m", "Unrelated", branch+"^{tree}"))
		}, "no single merge base"},
		{"replace ref that fakes the ancestry", twoCommits, func(t *testing.T, repo, branch string) {
			head := closeGit(t, repo, "rev-parse", "refs/remotes/origin/main")
			fake := closeGit(t, repo, "commit-tree", "-m", "Fake", "-p", branch, head+"^{tree}")
			closeGit(t, repo, "replace", head, fake)
		}, "not merged into origin/main"},
		{"amended commit", func(t *testing.T, checkout string) {
			writeAndCommit(t, checkout, "feature.txt", "first try\n")
			if err := os.WriteFile(filepath.Join(checkout, "feature.txt"), []byte("feature\n"), 0o600); err != nil {
				t.Error(err)
			}
			closeGit(t, checkout, "commit", "-qa", "--amend", "-m", "Amended")
		}, squashAndPublish, "reflog holds commits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := initMergedRepository(t)
			service, worker := startFinishedWriter(t, repo, tc.work)
			tc.merge(t, repo, worker.Worktree.Branch)

			requireWorktreeKept(t, service, worker, closeWriterFor(t, service, worker), tc.reason)
		})
	}
}

// Commits added after the squash leave the files as they were squashed, but
// origin/main never took them.
func TestCloseKeepsCommitsAddedAndRevertedAfterTheSquash(t *testing.T) {
	t.Parallel()
	repo := initMergedRepository(t)
	service, worker := startFinishedWriter(t, repo, twoCommits)
	squashAndPublish(t, repo, worker.Worktree.Branch)
	writeAndCommit(t, worker.Worktree.Path, "later.txt", "later\n")
	closeGit(t, worker.Worktree.Path, "revert", "--no-edit", "HEAD")

	requireWorktreeKept(t, service, worker, closeWriterFor(t, service, worker), "names the branch tip")
}

// A merged worktree stays when its branch could not be deleted with it.
func TestCloseKeepsAMergedWorktreeWhoseBranchItCannotDelete(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(t *testing.T, repo, branch string)
		reason string
	}{
		"packed ref": {func(t *testing.T, repo, _ string) {
			closeGit(t, repo, "pack-refs", "--all")
		}, "not a loose file"},
		"second checkout": {func(t *testing.T, repo, branch string) {
			closeGit(t, repo, "worktree", "add", "-q", "--force", filepath.Join(t.TempDir(), "second"), branch)
		}, "also checked out at"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := initMergedRepository(t)
			service, worker := startFinishedWriter(t, repo, twoCommits)
			squashAndPublish(t, repo, worker.Worktree.Branch)
			tc.change(t, repo, worker.Worktree.Branch)

			requireWorktreeKept(t, service, worker, closeWriterFor(t, service, worker), tc.reason)
			record, err := service.loadWorktreeRemoval(worker)
			if err != nil || record != nil {
				t.Fatalf("record = %+v, %v, want no acceptance", record, err)
			}
		})
	}
}

// What changes after the last inspection keeps the worktree and the branch.
func TestMergedRemovalRechecksBeforeItRemovesTheWorktree(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(t *testing.T, repo string, tree *Worktree)
		reason string
	}{
		"ignored file": {func(t *testing.T, _ string, tree *Worktree) {
			if err := os.WriteFile(filepath.Join(tree.Path, "late.log"), []byte("late"), 0o600); err != nil {
				t.Error(err)
			}
		}, "ignored files"},
		"other branch": {func(t *testing.T, _ string, tree *Worktree) {
			closeGit(t, tree.Path, "switch", "-q", "-c", "other")
		}, "checkout moved"},
		"origin/main rewound": {func(t *testing.T, repo string, tree *Worktree) {
			publish(t, repo, tree.BaseCommit)
		}, "not merged into origin/main"},
		"merge driver": {func(t *testing.T, repo string, _ *Worktree) {
			closeGit(t, repo, "config", "merge.text.driver", "false")
		}, "custom merge driver"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := initMergedRepository(t)
			service, worker := startFinishedWriter(t, repo, twoCommits)
			squashAndPublish(t, repo, worker.Worktree.Branch)
			review, err := service.cleanupCandidate(worker.ID)
			if err != nil {
				t.Fatal(err)
			}
			review.skipIgnored, review.allowMerged, review.deleteBranch = true, true, true
			review.authority = removalByClose
			preview, err := service.inspectReview(t.Context(), review)
			if err != nil || preview.Token == "" {
				t.Fatalf("preview = %+v, %v", preview, err)
			}
			var once sync.Once
			review.beforeRemove = func(CleanupPreview) string {
				once.Do(func() { tc.change(t, repo, worker.Worktree) })
				return ""
			}

			_, err = service.removeInspectedWorktree(t.Context(), review, preview.Token)

			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("error = %v, want %q", err, tc.reason)
			}
			if _, err := os.Stat(worker.Worktree.Path); err != nil {
				t.Fatalf("the worktree is gone: %v", err)
			}
			if !branchExists(t, repo, worker.Worktree.Branch) {
				t.Fatal("the branch is gone")
			}
		})
	}
}

// A merge that changes nothing only because attributes or a driver dropped the
// writer's side is no proof.
func TestCloseIgnoresMergeAttributesAndDriversInTheSquashProof(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		configure func(t *testing.T, repo string)
		reason    string
	}{
		"committed union attribute": {func(t *testing.T, repo string) {
			writeAndCommit(t, repo, ".gitattributes", "list.txt merge=union\n")
		}, "not merged into origin/main"},
		"default union driver": {func(t *testing.T, repo string) {
			closeGit(t, repo, "config", "merge.default", "union")
		}, "not merged into origin/main"},
		"repository attributes file": {func(t *testing.T, repo string) {
			if err := os.WriteFile(filepath.Join(repo, ".git", "info", "attributes"), []byte("list.txt merge=union\n"), 0o600); err != nil {
				t.Error(err)
			}
		}, "info/attributes"},
		"custom driver": {func(t *testing.T, repo string) {
			writeAndCommit(t, repo, ".gitattributes", "list.txt merge=keep\n")
			closeGit(t, repo, "config", "merge.keep.driver", "true")
		}, "custom merge driver"},
		// This one would report the writer's side as merged if it ran.
		"driver named text": {func(t *testing.T, repo string) {
			closeGit(t, repo, "config", "merge.text.driver", "cp %B %A")
		}, "custom merge driver"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := initMergedRepository(t)
			service, worker := startFinishedWriter(t, repo, func(t *testing.T, checkout string) {
				writeAndCommit(t, checkout, "list.txt", strings.Replace(mergedFileLines, "two\n", "", 1))
			})
			// origin/main changed the line that the writer removed.
			writeAndCommit(t, repo, "list.txt", strings.Replace(mergedFileLines, "two", "TWO", 1))
			tc.configure(t, repo)
			claimSquash(t, repo, worker.Worktree.Branch)
			publish(t, repo, "HEAD")

			requireWorktreeKept(t, service, worker, closeWriterFor(t, service, worker), tc.reason)
		})
	}
}

// Files that no commit holds keep a merged worktree, ignored ones too.
func TestCloseKeepsAMergedWorktreeThatHoldsOtherFiles(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ file, reason string }{
		"untracked": {"notes.txt", "uncommitted files"},
		"ignored":   {"output.log", "ignored files"},
		"modified":  {"feature.txt", "uncommitted files"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := initMergedRepository(t)
			service, worker := startFinishedWriter(t, repo, twoCommits)
			squashAndPublish(t, repo, worker.Worktree.Branch)
			file := filepath.Join(worker.Worktree.Path, tc.file)
			if err := os.WriteFile(file, []byte("local data"), 0o600); err != nil {
				t.Fatal(err)
			}

			requireWorktreeKept(t, service, worker, closeWriterFor(t, service, worker), tc.reason)
			if _, err := os.Stat(file); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCloseKeepsAMergedWorktreeThatAnotherWorkerUses(t *testing.T) {
	t.Parallel()
	repo := initMergedRepository(t)
	var once sync.Once // the reviewer's run must not repeat the writer's work
	service, worker := startFinishedWriter(t, repo, func(t *testing.T, checkout string) {
		once.Do(func() { twoCommits(t, checkout) })
	})
	squashAndPublish(t, repo, worker.Worktree.Branch)
	receipt, err := service.Start(StartInput{
		Repository: worker.Worktree.Path, Runtime: RuntimeOpenCode, Role: readOnly,
		Model: "github-copilot/gpt-5.6-luna", Task: "Review the work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	result := closeWriterFor(t, service, worker)

	requireWorktreeKept(t, service, worker, result, "used by worker "+receipt.WorkerID)
}

// mergedAcceptance closes nothing: it is the record a close saves for merged
// work, as a service that crashed right after leaves it.
func mergedAcceptance(t *testing.T, worker Worker) worktreeRemoval {
	t.Helper()
	tree := worker.Worktree
	tip := closeGit(t, worker.Repository, "rev-parse", "refs/heads/"+tree.Branch)
	evidence, err := branchEvidence(tree.CommonDir, tree.Branch, tip)
	if err != nil {
		t.Fatal(err)
	}

	return worktreeRemoval{Worktree: *tree, Checked: true, Accepted: &removalAcceptance{
		Operation: "op-crashed", Authority: removalByClose, Head: tip, Token: "accepted-token",
		BranchTip: tip, BranchEvidence: evidence, DeleteBranch: true,
		Integrated: closeGit(t, worker.Repository, "rev-parse", "refs/remotes/origin/main"),
	}}
}

// The branch step checks the proof and the branch again, so a new commit or a
// rewritten origin/main after the acceptance keeps the branch.
func TestAcceptedMergedBranchRemovalRechecksBeforeItDeletes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change  func(t *testing.T, repo, branch, base string)
		removed bool
	}{
		"unchanged": {func(*testing.T, string, string, string) {}, true},
		"origin/main moved on": {func(t *testing.T, repo, _, _ string) {
			writeAndCommit(t, repo, "other.txt", "other\n")
			publish(t, repo, "HEAD")
		}, true},
		"origin/main rewound": {func(t *testing.T, repo, _, base string) {
			publish(t, repo, base)
		}, false},
		"new commit on the branch": {func(t *testing.T, repo, branch, _ string) {
			closeGit(t, repo, "update-ref", "refs/heads/"+branch,
				closeGit(t, repo, "commit-tree", "-m", "Late", "-p", branch, branch+"^{tree}"))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := initMergedRepository(t)
			_, worker := startFinishedWriter(t, repo, twoCommits)
			squashAndPublish(t, repo, worker.Worktree.Branch)
			record := mergedAcceptance(t, worker)
			closeGit(t, repo, "worktree", "remove", worker.Worktree.Path)
			tc.change(t, repo, worker.Worktree.Branch, worker.Worktree.BaseCommit)

			removed, kept, err := removeAcceptedBranch(t.Context(), worker.Repository, worker.Worktree, record.Accepted)

			if err != nil || removed != tc.removed || (kept == "") != tc.removed ||
				branchExists(t, repo, worker.Worktree.Branch) == tc.removed {
				t.Fatalf("removed = %v, kept = %q, %v", removed, kept, err)
			}
		})
	}
}

func TestRestartFinishesTheBranchStepOfAMergedRemoval(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	repo := initMergedRepository(t)
	_, worker, shutdown := startFinishedWriterIn(t, stateDir, repo, twoCommits)
	squashAndPublish(t, repo, worker.Worktree.Branch)
	shutdown()
	writeRemovalRecord(t, stateDir, worker, mergedAcceptance(t, worker))
	closeGit(t, repo, "worktree", "remove", worker.Worktree.Path)

	restartService(t, stateDir)

	waitUntil(t, "the branch to go", func() bool { return !branchExists(t, repo, worker.Worktree.Branch) })
}

func TestMergedRemovalKeepsIgnoredFileAddedDuringFinalProbe(t *testing.T) {
	repo := initMergedRepository(t)
	service, worker := startFinishedWriter(t, repo, twoCommits)
	squashAndPublish(t, repo, worker.Worktree.Branch)
	review, err := service.cleanupCandidate(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	review.skipIgnored, review.allowMerged, review.deleteBranch = true, true, true
	review.authority = removalByClose
	preview, err := service.inspectReview(t.Context(), review)
	if err != nil || preview.Token == "" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	late := filepath.Join(worker.Worktree.Path, "late.log")
	probes := 0
	review.beforeRemove = func(CleanupPreview) string {
		probes++
		if probes == 2 {
			if err := os.WriteFile(late, []byte("late"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return ""
	}
	_, err = service.removeInspectedWorktree(t.Context(), review, preview.Token)
	if probes != 2 || err == nil || !strings.Contains(err.Error(), "ignored files") {
		t.Errorf("probes = %d, want refusal after final probe, got %v", probes, err)
	}
	if data, err := os.ReadFile(late); err != nil || string(data) != "late" {
		t.Fatalf("late file = %q, %v", data, err)
	}
	requireCloseState(t, worker, true, true)
}
