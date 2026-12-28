package core

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func cleanupRepository(t *testing.T) string {
	t.Helper()
	repo := initStartupTestRepository(t)
	writeAndCommit(t, repo, "tax.txt", "19\n")
	writeAndCommit(t, repo, "launch.sh", "#!/bin/sh\n")
	closeGit(t, repo, "config", "core.filemode", "false")
	return repo
}

func hideTaxEdit(t *testing.T, path string) {
	t.Helper()
	hideSameSizeEdit(t, path, "tax.txt")
}

// Cache a deliberately old timestamp, then restore it after a same-size
// edit. Git will trust that timestamp independently of the filesystem clock.
func hideSameSizeEdit(t *testing.T, path, name string) {
	t.Helper()
	closeGit(t, path, "config", "core.trustctime", "false")
	closeGit(t, path, "config", "core.checkStat", "minimal")
	file := filepath.Join(path, name)
	stamp := time.Unix(1000000000, 0)
	if err := os.Chtimes(file, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	closeGit(t, path, "update-index", "--refresh")
	if err := os.WriteFile(file, []byte("21\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if got := closeGit(t, path, "show", "HEAD:"+name); got != "19" {
		t.Fatalf("committed value = %q", got)
	}
	if got := closeGit(t, path, "status", "--porcelain"); got != "" {
		t.Fatalf("expected a Git-clean checkout, got %q", got)
	}
}

func requireTaxEdit(t *testing.T, worker Worker) {
	t.Helper()
	value, err := os.ReadFile(filepath.Join(worker.Worktree.Path, "tax.txt"))
	if err != nil || string(value) != "21\n" || !branchExists(t, worker.Repository, worker.Worktree.Branch) {
		t.Fatalf("expected local value 21 and the writer branch, got %q, %v", value, err)
	}
}

func TestRemovalProtectsHiddenChangesOnClose(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"bytes", "mode"} {
		t.Run(name, func(t *testing.T) {
			service, worker := startFinishedWriter(t, cleanupRepository(t), nil)
			path := worker.Worktree.Path
			script := filepath.Join(path, "launch.sh")
			if name == "bytes" {
				hideTaxEdit(t, path)
			} else {
				if err := os.Chmod(script, 0755); err != nil {
					t.Fatal(err)
				}
				if got := closeGit(t, path, "status", "--porcelain"); got != "" {
					t.Fatalf("Git saw the mode change: %q", got)
				}
			}
			for range 2 {
				result := closeWriterFor(t, service, worker)
				if name == "bytes" {
					requireTaxEdit(t, worker)
				} else if info, err := os.Stat(script); err != nil || info.Mode()&0100 == 0 {
					t.Fatalf("lost executable script: %v, %v", info, err)
				}
				requireWorktreeKept(t, service, worker, result, "committed tree")
				if !strings.Contains(result.WorktreeKept, "Save") {
					t.Fatalf("missing safe next step: %s", result.WorktreeKept)
				}
			}
		})
	}
}

func TestRemovalProtectsHiddenEditAfterArchivePreview(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	service, worker, shutdown := startFinishedWriterIn(t, state, cleanupRepository(t), nil)
	path := worker.Worktree.Path
	closeGit(t, path, "worktree", "lock", path)
	requireWorktreeKept(t, service, worker, closeWriterFor(t, service, worker), "locked")
	closeGit(t, path, "worktree", "unlock", path)
	shutdown()

	archive := NewArchivedCleanup(state, worker.ID)
	preview, err := archive.Preview(t.Context())
	if err != nil || preview.Token == "" {
		t.Fatalf("clean preview = %+v, %v", preview, err)
	}
	hideTaxEdit(t, path)
	for range 2 {
		if _, err := archive.Remove(t.Context(), preview.Token); err == nil || !strings.Contains(err.Error(), "committed tree") {
			t.Fatalf("stale confirmation: %v", err)
		}
		requireTaxEdit(t, worker)
	}
	blocked, err := archive.Preview(t.Context())
	if err != nil || blocked.Token != "" || !strings.Contains(blocked.Blocked, "committed tree") {
		t.Fatalf("new preview = %+v, %v", blocked, err)
	}
	if _, err := os.Stat(filepath.Join(state, worktreeRemovalFilename(worker.ID))); !os.IsNotExist(err) {
		t.Fatalf("unexpected removal record: %v", err)
	}
}

func TestRemovalProtectsHiddenEditAfterLockedInspection(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		repo := cleanupRepository(t)
		service, worker := startFinishedWriter(t, repo, nil)
		if merged {
			writeAndCommit(t, worker.Worktree.Path, "extra", "saved")
			publish(t, repo, worker.Worktree.Branch)
		}
		review, err := service.cleanupCandidate(worker.ID)
		if err != nil {
			t.Fatal(err)
		}
		review.authority, review.deleteBranch, review.allowMerged = removalByClose, true, true
		preview, err := service.inspectReview(t.Context(), review)
		if err != nil || preview.Token == "" {
			t.Fatalf("preview = %+v, %v", preview, err)
		}
		var once sync.Once
		review.beforeRemove = func(CleanupPreview) string {
			once.Do(func() { hideTaxEdit(t, worker.Worktree.Path) })
			return ""
		}
		_, err = service.removeInspectedWorktree(t.Context(), review, preview.Token)
		requireTaxEdit(t, worker)
		if err == nil || !strings.Contains(err.Error(), "committed tree") {
			t.Fatalf("removal error = %v", err)
		}
		if record := loadRemoval(t, service, worker); !record.Failed || record.Removed || record.BranchRemoved {
			t.Fatalf("unexpected removal record = %+v", record)
		}
	}
}

func TestRemovalProtectsHiddenEditAcrossRestart(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	_, worker, shutdown := startFinishedWriterIn(t, state, cleanupRepository(t), nil)
	shutdown()
	record := acceptedRecord(t, worker, removalByClose, true)
	before := writeRemovalRecord(t, state, worker, record)
	hideTaxEdit(t, worker.Worktree.Path)

	restarted := restartService(t, state)
	preview, err := restarted.PreviewCleanup(worker.ID)
	if err != nil || preview.Pending == "" || preview.Token != "" || !strings.Contains(preview.Blocked, "committed tree") {
		t.Fatalf("recovered preview = %+v, %v", preview, err)
	}
	requireWorktreeKept(t, restarted, worker, closeWriterFor(t, restarted, worker), "committed tree")
	requireTaxEdit(t, worker)
	if string(readRemovalBytes(t, state, worker)) != string(before) {
		t.Fatal("retry replaced the interrupted acceptance")
	}
}

func TestRemovalProtectsHiddenEditDuringStartRecovery(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	entered := make(chan struct{})
	service := newStartupTestService(t, state, startupTestBackend{entered: entered})
	receipt, err := service.Start(StartInput{Repository: cleanupRepository(t), Runtime: RuntimeOpenCode, Role: writing, Task: "Write"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStartupBackend(t, service, receipt.RequestID, entered)
	worker := readWorkerRecord(t, state, receipt.RequestID)
	hideTaxEdit(t, worker.Worktree.Path)
	restarted := restartService(t, state)
	requireTaxEdit(t, worker)
	status, err := restarted.Status(receipt.RequestID)
	if err != nil || !strings.Contains(status.Error, "committed tree") {
		t.Fatalf("recovered start = %+v, %v", status, err)
	}
}

func TestRemovalProtectsHiddenChangesInAutomaticPaths(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, cleanupRepository(t), nil)
	hideTaxEdit(t, worker.Worktree.Path)
	if reason, missing := inspectFinishedWorktree(t.Context(), worker, true); reason != "" || missing {
		t.Fatalf("auto-archive considered hidden work finished: %q, missing %t", reason, missing)
	}
	if kept := service.removeUnchangedWorktree(t.Context(), runOf(t, service, worker.ID), nil); !strings.Contains(kept, "committed tree") {
		t.Fatalf("rejected start cleanup = %q", kept)
	}
	requireTaxEdit(t, worker)
}

func TestRemovalKeepsAStartWhoseRegistrationFileIsMissing(t *testing.T) {
	t.Parallel()
	c := newCrashedStart(t)
	tree := c.worker.Worktree
	if err := os.Remove(filepath.Join(tree.Path, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree.Path, "tax.txt"), []byte("21\n"), 0600); err != nil {
		t.Fatal(err)
	}
	restarted := restartService(t, c.stateDir)
	requireTaxEdit(t, c.worker)
	if status, err := restarted.Status(c.requestID); err != nil || !strings.Contains(status.Error, "Save local work") {
		t.Fatalf("missing safe next step: %s, %v", status.Error, err)
	}
	if readWorkerRecord(t, c.stateDir, c.requestID).WorktreeRemoved {
		t.Fatal("the missing registration file was mistaken for a removed worktree")
	}
}

func TestRemovalProtectsConvertedBytesEvenWithCleanGitStatus(t *testing.T) {
	t.Parallel()
	repo := cleanupRepository(t)
	writeAndCommit(t, repo, ".gitattributes", "tax.txt text eol=crlf\n")
	service, worker := startFinishedWriter(t, repo, nil)
	if status := closeGit(t, worker.Worktree.Path, "status", "--porcelain"); status != "" {
		t.Fatalf("unexpected status = %q", status)
	}
	requireWorktreeKept(t, service, worker, closeWriterFor(t, service, worker), "committed tree")
	if got, err := os.ReadFile(filepath.Join(worker.Worktree.Path, "tax.txt")); err != nil || string(got) != "19\r\n" {
		t.Fatalf("converted file = %q, %v", got, err)
	}
}

func TestRemovalNeverConfirmsAnUncheckedExternalRemoval(t *testing.T) {
	t.Parallel()
	service, worker := startFinishedWriter(t, cleanupRepository(t), nil)
	review, err := service.cleanupCandidate(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	review.authority, review.deleteBranch = removalByClose, true
	preview, err := service.inspectReview(t.Context(), review)
	if err != nil || preview.Token == "" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	review.beforeRemove = func(CleanupPreview) string {
		closeGit(t, worker.Repository, "worktree", "remove", "--", worker.Worktree.Path)
		return ""
	}
	result, err := service.removeInspectedWorktree(t.Context(), review, preview.Token)
	if err == nil || result.Path != "" || !branchExists(t, worker.Repository, worker.Worktree.Branch) {
		t.Fatalf("external removal was treated as the service's own: %+v, %v", result, err)
	}
	if record := loadRemoval(t, service, worker); !record.Failed || record.Removed || record.BranchRemoved {
		t.Fatalf("unexpected removal record = %+v", record)
	}
}

func TestCleanupPreviewChecksContentEvenWithUnmergedCommits(t *testing.T) {
	t.Parallel()
	service, w := startFinishedWriter(t, cleanupRepository(t), func(t *testing.T, path string) {
		closeGit(t, path, "commit", "--allow-empty", "-m", "Unmerged work")
	})
	hideTaxEdit(t, w.Worktree.Path)
	preview, err := service.PreviewCleanup(w.ID)
	if err != nil || len(preview.Unmerged) == 0 || !strings.Contains(preview.Blocked, "committed tree") || preview.Token != "" {
		t.Fatalf("expected unmerged work and hidden edits: %+v, %v", preview, err)
	}
	requireTaxEdit(t, w)
}
