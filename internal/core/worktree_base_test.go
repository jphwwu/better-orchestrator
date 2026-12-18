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
	t.Parallel()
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
	if tree == nil || tree.BaseCommit != old || tree.BaseRef != "refs/tags/old" {
		t.Fatalf("worktree = %+v, want base refs/tags/old at %s", tree, old)
	}
	if head, err := gitOutput(t.Context(), tree.Path, "rev-parse", "HEAD"); err != nil || head != old {
		t.Fatalf("worktree HEAD = %q, %v; want %s", head, err, old)
	}
}

func TestStartWithAnUnknownBaseCreatesNothing(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func gitFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitOutput(t.Context(), dir, append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// baseWorktree creates a worktree from the given base in a repo whose tag
// "old" is one commit behind HEAD and whose origin/main points at "old".
func baseWorktree(t *testing.T, ref string) (*Worktree, string) {
	t.Helper()
	repo := initStartupTestRepository(t)
	old := commitOnTop(t, repo)
	gitFixture(t, repo, "update-ref", "refs/remotes/origin/main", old)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})
	base, err := resolveWorktreeBase(t.Context(), repo, ref)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := service.createWorktree(t.Context(), repo, "base-worker", base)
	if err != nil {
		t.Fatal(err)
	}
	gitFixture(t, tree.Path, "commit", "-qm", "Worker commit", "--allow-empty")

	return tree, old
}

func TestCleanupBaseFollowsARemoteRefTheBranchIsLaterMergedInto(t *testing.T) {
	t.Parallel()
	tree, old := baseWorktree(t, "origin/main")
	if tree.BaseRef != "refs/remotes/origin/main" || tree.BaseCommit != old {
		t.Fatalf("worktree base = %q at %q", tree.BaseRef, tree.BaseCommit)
	}
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	if base, err := cleanupBase(t.Context(), tree, tree.Path); err != nil || base != old {
		t.Fatalf("base before merge = %q, %v", base, err)
	}

	gitFixture(t, tree.Path, "update-ref", "refs/remotes/origin/main", head)

	base, err := cleanupBase(t.Context(), tree, tree.Path)
	if err != nil || !branchMerged(t.Context(), tree.Path, base, head) {
		t.Fatalf("base after merge = %q, %v; branch not recognised as merged", base, err)
	}
}

func TestCleanupBaseOfHEADStillSeesUnmergedCommits(t *testing.T) {
	t.Parallel()
	tree, old := baseWorktree(t, "HEAD")
	if !strings.HasPrefix(tree.BaseRef, "refs/heads/") {
		t.Fatalf("base ref = %q, want the current branch", tree.BaseRef)
	}
	base, err := cleanupBase(t.Context(), tree, tree.Path)
	if err != nil || base == gitFixture(t, tree.Path, "rev-parse", "HEAD") {
		t.Fatalf("base = %q, %v; it moved with the worker's HEAD", base, err)
	}
	if commits := gitFixture(t, tree.Path, "log", "--format=%H", base+"..HEAD"); commits == "" {
		t.Fatalf("no unmerged commits after base %s (old %s)", base, old)
	}
}

func TestCleanupBaseOfASHAUsesTheRecordedCommit(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	old := commitOnTop(t, repo)
	base, err := resolveWorktreeBase(t.Context(), repo, old)
	if err != nil || base.Ref != "" || base.Commit != old {
		t.Fatalf("base = %+v, %v", base, err)
	}
	tree := &Worktree{BaseRef: "HEAD", BaseCommit: old}
	if got, err := cleanupBase(t.Context(), tree, repo); err != nil || got != old {
		t.Fatalf("a bare ref must not be resolved: %q, %v", got, err)
	}
}

func TestRetriedStartReplaysEvenAfterItsBaseRefIsGone(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitOnTop(t, repo)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{}, 1)})
	input := StartInput{Repository: repo, Runtime: RuntimeOpenCode, Role: writing, Base: "old", SubmissionID: "retry", Task: "Write"}

	first, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	gitFixture(t, repo, "tag", "-d", "old")

	again, err := service.Start(input)
	if err != nil || again.RequestID != first.RequestID {
		t.Fatalf("retry = %+v, %v; want receipt %s", again, err, first.RequestID)
	}
}

func TestWriterMergeBaseUsesTheSelectedRefOrStartingBranch(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{entered: make(chan struct{})})
	gitFixture(t, repo, "branch", "chosen")
	for worker, ref := range map[string]string{"default": "", "chosen": "refs/heads/chosen", "pinned": gitFixture(t, repo, "rev-parse", "HEAD")} {
		var base worktreeBase
		var err error
		if ref != "" {
			base, err = resolveWorktreeBase(t.Context(), repo, ref)
			if err != nil {
				t.Fatal(err)
			}
		}
		tree, err := service.createWorktree(t.Context(), repo, worker, base)
		if err != nil {
			t.Fatal(err)
		}
		want := ref
		if want == "" {
			want = gitFixture(t, repo, "symbolic-ref", "HEAD")
		}
		if got := service.workerDescriptor(Worker{Role: writing, Worktree: tree}).MergeBase; got != want {
			t.Errorf("selected %q: merge base = %q, want %q", ref, got, want)
		}
	}
}
