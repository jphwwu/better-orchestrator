package core

import (
	"os"
	"path/filepath"
	"testing"
)

// Leave the committed tree and the actual file intact. Only the repository's
// copy of the blob is missing, as it can be in an offline partial clone.
func moveFixtureBlob(t *testing.T, repo string) func() {
	t.Helper()
	id := closeGit(t, repo, "rev-parse", "HEAD:tax.txt")
	if len(id) != 40 && len(id) != 64 {
		t.Fatalf("unexpected object name %q", id)
	}
	object := filepath.Join(repo, ".git", "objects", id[:2], id[2:])
	saved := filepath.Join(t.TempDir(), "saved")
	if err := os.Rename(object, saved); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Rename(saved, object); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMissingCommitBlobPreventsTransfer(t *testing.T) {
	t.Parallel()
	repo := cleanupRepository(t)
	f := startCheckFixture(t, t.TempDir(), StartInput{Repository: repo, CheckCommands: []string{"make verify"}}, nil)
	f.writer.reply <- "Done."
	f.wait(f.receipt.RequestID)
	restore := moveFixtureBlob(t, repo)
	c := inspectChanges(t, f.Service, f.receipt.RequestID, true)
	if c.Acceptance.Ready || c.Transfer.Match != "unverified" {
		t.Errorf("missing blob accepted: %+v %+v", c.Transfer, c.Acceptance)
	}
	restore()
	c = inspectChanges(t, f.Service, f.receipt.RequestID, true)
	if !c.Acceptance.Ready || c.Transfer.Match != "verified" {
		t.Fatalf("complete repository rejected: %+v %+v", c.Transfer, c.Acceptance)
	}
}

func TestMissingCommitBlobKeepsLastCopy(t *testing.T) {
	t.Parallel()
	repo := cleanupRepository(t)
	service, w := startFinishedWriter(t, repo, nil)
	restore := moveFixtureBlob(t, repo)
	defer restore()
	result := closeWriterFor(t, service, w)
	requireWorktreeKept(t, service, w, result, "committed tree")
	if b, err := os.ReadFile(filepath.Join(w.Worktree.Path, "tax.txt")); err != nil || string(b) != "19\n" || !branchExists(t, repo, w.Worktree.Branch) {
		t.Fatalf("missing file or branch: %q, %v", b, err)
	}
}
