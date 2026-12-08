package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// commitOnTop adds an empty commit to repo, tags the commit it replaced as HEAD
// "old" and returns that commit, so a test has an older commit to start from.
func commitOnTop(t *testing.T, repo string) string {
	t.Helper()
	old, err := gitOutput(t.Context(), repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gitOutput(t.Context(), repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
		"commit", "-qm", "Newer commit", "--allow-empty"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitOutput(t.Context(), repo, "tag", "old", old); err != nil {
		t.Fatal(err)
	}

	return old
}

func TestWritingStartCreatesItsWorktreeAtTheChosenBase(t *testing.T) {
	stateDir := t.TempDir()
	repo := initStartupTestRepository(t)
	old := commitOnTop(t, repo)
	entered := make(chan struct{})
	service := newStartupTestService(t, stateDir, startupTestBackend{entered: entered})

	receipt, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Role: writing, Base: "old", Task: "Write"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered

	tree := readWorkerRecord(t, stateDir, receipt.RequestID).Worktree
	if tree == nil || tree.BaseCommit != old || tree.BaseRef != "old" {
		t.Fatalf("worktree = %+v, want base old at %s", tree, old)
	}
	if head, err := gitOutput(t.Context(), tree.Path, "rev-parse", "HEAD"); err != nil || head != old {
		t.Fatalf("worktree HEAD = %q, %v; want %s", head, err, old)
	}
}

func TestStartWithAnUnknownBaseCreatesNothing(t *testing.T) {
	stateDir := t.TempDir()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, stateDir, startupTestBackend{entered: make(chan struct{})})

	_, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Role: writing, Base: "origin/nowhere", Task: "Write"})
	if err == nil || !strings.Contains(err.Error(), `"origin/nowhere"`) {
		t.Fatalf("error = %v, want it to name the ref", err)
	}
	if len(service.List().Workers) != 0 {
		t.Fatalf("workers = %+v, want none", service.List().Workers)
	}
	if entries, _ := os.ReadDir(filepath.Join(stateDir, "worktrees")); len(entries) != 0 {
		t.Fatalf("worktrees = %v, want none", entries)
	}
}

func TestBaseOnAReadOnlyWorkerFails(t *testing.T) {
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})

	for _, role := range []string{"", readOnly} {
		_, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Role: role, Base: "HEAD", Task: "Read"})
		if err == nil || !strings.HasPrefix(err.Error(), "base applies only to writing workers") {
			t.Fatalf("role %q: error = %v", role, err)
		}
	}
}

func TestPreviewShowsTheResolvedBaseCommit(t *testing.T) {
	repo := initStartupTestRepository(t)
	old := commitOnTop(t, repo)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})

	preview, err := service.PreviewWorkerStart(WorkerStartOptions{Role: writing, Repository: repo, Base: "old"})
	if err != nil {
		t.Fatal(err)
	}
	if preview.BaseCommit != old || preview.BaseRef != "old" {
		t.Fatalf("preview base = %q at %q, want old at %s", preview.BaseRef, preview.BaseCommit, old)
	}
	if _, err := service.PreviewWorkerStart(WorkerStartOptions{Role: writing, Base: "old"}); err == nil {
		t.Fatal("a preview with base and no repository succeeded")
	}
}
