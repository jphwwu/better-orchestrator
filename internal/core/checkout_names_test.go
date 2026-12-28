package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func requireDirectoryEntry(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == name {
			return
		}
	}
	t.Fatalf("no exact directory entry %q in %v", name, entries)
}

func renameCheckoutEntry(t *testing.T, dir, from, to string) {
	t.Helper()
	if err := os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)); err != nil {
		t.Fatal(err)
	}
	requireDirectoryEntry(t, dir, to)
	if _, err := os.Lstat(filepath.Join(dir, from)); os.IsNotExist(err) {
		t.Skip("filesystem distinguishes these spellings")
	} else if err != nil {
		t.Fatal(err)
	}
}

func TestCheckoutVerifiesExactPathComponents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, from, to string }{
		{"file", "invoice", "Invoice"},
		{"parent", "billing", "Billing"},
		{"accent", "café", "Café"},
		{"normalization", "café", "cafe\u0301"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := initStartupTestRepository(t)
			if err := os.Mkdir(filepath.Join(repo, "billing"), 0700); err != nil {
				t.Fatal(err)
			}
			writeAndCommit(t, repo, "billing/invoice", "19")
			writeAndCommit(t, repo, "café", "21")
			checkout := filepath.Join(t.TempDir(), "fresh")
			gitFixture(t, repo, "worktree", "add", "--detach", checkout, "HEAD")
			requireDirectoryEntry(t, checkout, "café")
			clean := checkoutRevision(t.Context(), checkout)
			if clean.Tree != gitFixture(t, checkout, "rev-parse", "HEAD^{tree}") {
				t.Fatalf("fresh checkout: %+v", clean)
			}
			dir := checkout
			if tc.name == "file" {
				dir = filepath.Join(checkout, "billing")
			}
			renameCheckoutEntry(t, dir, tc.from, tc.to)
			changed := checkoutRevision(t.Context(), checkout)
			dirty := changed.uncommitted(t.Context(), checkout)
			if changed.Tree != "" || !changed.TreeUnavailable || !strings.Contains(changed.TreeError, "spelling") ||
				strings.Contains(changed.TreeError, tc.from) || dirty != nil ||
				strings.Contains(changed.task("Inspect", dirty), "(clean)") || changed.match(clean) != "unverified" {
				t.Fatalf("hidden rename: %+v", changed)
			}
		})
	}
}

func TestCheckoutVerifiesExplicitlyCommittedRename(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	writeAndCommit(t, repo, "invoice", "19")
	f := startCheckFixture(t, t.TempDir(), StartInput{Repository: repo, CheckCommands: []string{"make verify"}}, nil)
	gitFixture(t, f.checkout, "mv", "invoice", "temporary")
	gitFixture(t, f.checkout, "mv", "temporary", "Invoice")
	closeGit(t, f.checkout, "commit", "-qm", "Rename invoice")
	requireDirectoryEntry(t, f.checkout, "Invoice")
	f.writer.reply <- "Done."
	result := f.wait(f.receipt.RequestID)
	c := inspectChanges(t, f.Service, f.receipt.RequestID, true)
	if result.Uncommitted == nil || *result.Uncommitted || !c.Acceptance.Ready || c.Transfer.Match != "verified" {
		t.Fatalf("committed rename: %+v, %+v", result.RequestWorktreeOutcome, c.Acceptance)
	}
}

func TestArchivePreservesRenamedParentAfterPreview(t *testing.T) {
	t.Parallel()
	repo, state := initStartupTestRepository(t), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, "billing"), 0700); err != nil {
		t.Fatal(err)
	}
	writeAndCommit(t, repo, "billing/invoice", "19")
	service, worker, shutdown := startFinishedWriterIn(t, state, repo, nil)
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
	renameCheckoutEntry(t, path, "billing", "Billing")
	if got := gitFixture(t, path, "status", "--porcelain"); got != "" {
		t.Fatalf("Git saw the rename: %q", got)
	}
	for range 2 {
		if _, err := archive.Remove(t.Context(), preview.Token); err == nil || !strings.Contains(err.Error(), "spelling") {
			t.Fatalf("stale confirmation: %v", err)
		}
		requireDirectoryEntry(t, path, "Billing")
		if !branchExists(t, repo, worker.Worktree.Branch) {
			t.Fatal("lost branch")
		}
	}
	blocked, err := archive.Preview(t.Context())
	if err != nil || blocked.Token != "" || blocked.ContentVerified || !strings.Contains(blocked.Blocked, "Save") {
		t.Fatalf("new preview: %+v, %v", blocked, err)
	}
}

func TestCheckoutVerifiesGitlinkAndSymlinkNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"module", "link"} {
		t.Run(name, func(t *testing.T) {
			repo := initStartupTestRepository(t)
			if name == "module" {
				source := initStartupTestRepository(t)
				gitFixture(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", source, name)
				gitFixture(t, repo, "submodule", "deinit", "-f", "--", name)
			} else {
				if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), filepath.Join(repo, name)); err != nil {
					t.Fatal(err)
				}
				gitFixture(t, repo, "add", name)
			}
			gitFixture(t, repo, "commit", "-qm", "Add entry")
			if got := checkoutRevision(t.Context(), repo); got.Tree != gitFixture(t, repo, "rev-parse", "HEAD^{tree}") {
				t.Fatalf("original entry: %+v", got)
			}
			renameCheckoutEntry(t, repo, name, strings.ToUpper(name))
			if got := checkoutRevision(t.Context(), repo); !got.TreeUnavailable || !strings.Contains(got.TreeError, "spelling") {
				t.Fatalf("renamed entry: %+v", got)
			}
		})
	}
}
