package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorktreeSummaryListsFilesWithoutPatchesOrRevision(t *testing.T) {
	t.Parallel()
	fixture, tree := startChangesFixture(t)
	defer finishChangesFixture(t, fixture)

	if err := os.WriteFile(filepath.Join(tree.Path, "tracked.txt"), []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "tracked.txt"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Add tracked.txt"},
	} {
		if _, err := gitOutput(t.Context(), tree.Path, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tree.Path, "tracked.txt"), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree.Path, "new.txt"), []byte("new\n"), 0600); err != nil {
		t.Fatal(err)
	}

	workerID := fixture.receipt.WorkerID
	full, err := fixture.service.ReviewWorktreeChanges(t.Context(), workerID)
	if err != nil || full.Unstaged.Patch == "" || full.Committed.Patch == "" || full.Revision == (RequestRevision{}) {
		t.Fatalf("full inspection = %+v, %v", full, err)
	}

	summary, err := fixture.service.SummarizeWorktreeChanges(t.Context(), workerID)
	if err != nil || summary.Unavailable != "" {
		t.Fatalf("summary = %+v, %v", summary, err)
	}
	if len(summary.Committed.Files) != 1 || summary.Committed.Files[0] != "tracked.txt" ||
		len(summary.Unstaged.Files) != 1 || summary.Unstaged.Files[0] != "tracked.txt" ||
		len(summary.Untracked) != 1 || summary.Untracked[0] != "new.txt" {
		t.Fatalf("summary lacks the changed or untracked file: %+v", summary)
	}
	if summary.Unstaged.Patch != "" || summary.Committed.Patch != "" || summary.Revision != (RequestRevision{}) {
		t.Fatalf("summary carries a patch or a revision: %+v", summary)
	}
	if summary.Branch != full.Branch || summary.Path != full.Path {
		t.Fatalf("summary lost the branch or path: %+v", summary)
	}
}
