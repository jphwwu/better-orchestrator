package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestRequestRevisionFingerprintsTrackedAndUntrackedChanges(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	const tracked = "file with spaces.txt"
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	add := func() {
		t.Helper()
		if _, err := gitOutput(t.Context(), repo, "add", "--", tracked); err != nil {
			t.Fatal(err)
		}
	}
	read := func() RequestRevision {
		t.Helper()
		revision, err := readRequestRevision(t.Context(), repo)
		if err != nil {
			t.Fatal(err)
		}
		return revision
	}

	clean := read()
	if clean.Head == "" || clean.Changes != "" {
		t.Fatalf("initial revision = %+v, want clean HEAD", clean)
	}

	write(tracked, "index A")
	add()
	write(tracked, "working A")
	first := read()

	write(tracked, "index B")
	add()
	write(tracked, "working A")
	staged := read()

	write(tracked, "working B")
	dirty := read()

	if first.Head != clean.Head || staged.Head != clean.Head || dirty.Head != clean.Head {
		t.Fatalf("uncommitted changes altered HEAD: %+v, %+v, %+v", first, staged, dirty)
	}
	if len(first.Changes) != 64 || len(staged.Changes) != 64 || len(dirty.Changes) != 64 ||
		first.Changes == staged.Changes || staged.Changes == dirty.Changes {
		t.Fatalf("changed contents did not produce distinct hashes: %+v, %+v, %+v", first, staged, dirty)
	}
	write(".git/info/exclude", "ignored.txt\n")
	write("ignored.txt", "ignored")
	if ignored := read(); ignored != dirty {
		t.Fatalf("ignored file changed the revision: %+v -> %+v", dirty, ignored)
	}

	write("untracked.txt", "version one")
	untracked := read()
	write("untracked.txt", "version two")
	updated := read()
	if untracked.Changes == dirty.Changes || updated.Changes == untracked.Changes {
		t.Fatalf("untracked file did not affect the revision: %+v -> %+v -> %+v", dirty, untracked, updated)
	}
	if again := read(); again != updated {
		t.Fatalf("identical checkout produced a different revision: %+v -> %+v", updated, again)
	}
}

func TestCheckoutTreeMatchesGitForDirectoriesModesAndSymlinks(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			repo := t.TempDir()
			git := func(args ...string) string {
				t.Helper()
				out, err := gitOutput(t.Context(), repo, args...)
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			git("init", "--object-format="+format)
			if err := os.Mkdir(filepath.Join(repo, "bin"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, "bin", "run"), []byte("run"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("bin/run", filepath.Join(repo, "bin.link")); err != nil {
				t.Fatal(err)
			}

			observed := checkoutRevision(t.Context(), repo)
			git("add", "-A")
			if want := git("write-tree"); observed.Tree != want {
				t.Fatalf("checkout tree %q, Git tree %q", observed.Tree, want)
			}
		})
	}
}

func TestUncheckedIndexEntriesCannotVerifyEvidence(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			repo := initStartupTestRepository(t)
			path := filepath.Join(repo, "source")
			if err := os.WriteFile(path, []byte("tested"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"add", "source"}, {"update-index", flag, "source"}} {
				if _, err := gitOutput(t.Context(), repo, args...); err != nil {
					t.Fatal(err)
				}
			}
			review := Review{Status: "clean", Revision: checkoutRevision(t.Context(), repo)}
			if err := os.WriteFile(path, []byte("hidden edit"), 0600); err != nil {
				t.Fatal(err)
			}
			if got := review.MatchRevision(checkoutRevision(t.Context(), repo)); got != "unverified" {
				t.Fatalf("review after hidden edit: %s", got)
			}
		})
	}
}

func TestDirtySubmoduleCannotVerifyItsGitlink(t *testing.T) {
	t.Parallel()
	repo, err := filepath.EvalSymlinks(initStartupTestRepository(t))
	if err != nil {
		t.Fatal(err)
	}
	source := initStartupTestRepository(t)
	if _, err := gitOutput(t.Context(), repo, "-c", "protocol.file.allow=always", "submodule", "add", source, "module"); err != nil {
		t.Fatal(err)
	}
	current := checkoutRevision(t.Context(), repo)
	review := Review{Status: "clean", Revision: current}
	if got := review.MatchRevision(current); got != "verified" {
		t.Fatalf("clean initialized module: %s (%+v)", got, current)
	}
	if err := os.WriteFile(filepath.Join(repo, "module", "untracked"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := review.MatchRevision(checkoutRevision(t.Context(), repo)); got != "unverified" {
		t.Fatalf("dirty module with unchanged gitlink: %s", got)
	}
}

func TestRequestStillRunsWhenItsRevisionCannotBeRead(t *testing.T) {
	t.Parallel()
	service, backend := newModelService(t)
	repo := initStartupTestRepository(t)
	receipt, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Task: "Review."})
	if err != nil {
		t.Fatal(err)
	}
	first, err := service.Wait(t.Context(), receipt.RequestID)
	if err != nil || first.Status != completed || first.Revision.Head == "" {
		t.Fatalf("initial request = %+v, %v", first, err)
	}

	if err := os.WriteFile(filepath.Join(repo, ".git", "index"), []byte("invalid index"), 0600); err != nil {
		t.Fatal(err)
	}
	followUp, err := service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Review again."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.Wait(t.Context(), followUp.RequestID)
	if err != nil || result.Status != completed || !result.Revision.Unavailable {
		t.Fatalf("follow-up with unavailable revision = %+v, %v", result, err)
	}
	if got := backend.ran[len(backend.ran)-1]; !strings.HasSuffix(got, "Request revision: unavailable.\n\nReview again.") {
		t.Fatalf("worker did not receive the unavailable revision before its task: %q", got)
	}
}

func TestRequestRecordsAnUnbornRevisionAndRestoresItAfterRestart(t *testing.T) {
	t.Parallel()
	repo, stateDir := t.TempDir(), t.TempDir()
	if _, err := gitOutput(t.Context(), repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}

	const task = "Review without a commit."
	want := RequestRevision{Unborn: true, Tree: "4b825dc642cb6eb9a060e54bf8d69288fbee4904"}
	var requestID string
	if !t.Run("run request", func(t *testing.T) {
		service := newStartupTestService(t, stateDir, startupTestBackend{})
		backend := &modelBackend{}
		service.backends.Register(worker.OpenCode, backend)
		receipt, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Task: task})
		if err != nil {
			t.Fatal(err)
		}
		requestID = receipt.RequestID

		result, err := service.Wait(t.Context(), requestID)
		if err != nil || result.Status != completed || result.Revision != want {
			t.Fatalf("request with an unborn checkout = %+v, %v", result, err)
		}
		if got := backend.ran[0]; !strings.HasSuffix(got, "Request revision: no commits yet (clean).\n\n"+task) {
			t.Fatalf("worker did not receive the unborn revision before its task: %q", got)
		}
	}) {
		return
	}

	restored := restartService(t, stateDir)
	status, err := restored.Status(requestID)
	if err != nil || status.Revision != want {
		t.Fatalf("restored status = %+v, %v", status, err)
	}
	result, err := restored.Wait(t.Context(), requestID)
	if err != nil || result.Revision != want {
		t.Fatalf("restored result = %+v, %v", result, err)
	}
}

// Git takes a directory with HEAD, objects and refs for a repository
// although nothing in it is named .git.
func TestRequestRevisionDoesNotReadAnEmbeddedBareRepository(t *testing.T) {
	t.Parallel()
	repo, err := filepath.EvalSymlinks(initStartupTestRepository(t))
	if err != nil {
		t.Fatal(err)
	}
	clean, err := readRequestRevision(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	plantBareRepository(t, filepath.Join(repo, "sub"))

	revision, err := readRequestRevision(t.Context(), repo)

	if err == nil || revision.Head != clean.Head {
		t.Fatalf("revision = %+v, err = %v, want HEAD %s with unreadable changes", revision, err, clean.Head)
	}
}

// plantBareRepository gives dir the layout Git takes for a repository,
// with a configuration a worker could have written.
func plantBareRepository(t *testing.T, dir string) {
	t.Helper()
	for _, sub := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, contents := range map[string]string{
		"HEAD":   "ref: refs/heads/main\n",
		"config": "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = .\n\tfsmonitor = false\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRequestRevisionDoesNotReadAnUntrackedRepository(t *testing.T) {
	t.Parallel()
	repo, err := filepath.EvalSymlinks(initStartupTestRepository(t))
	if err != nil {
		t.Fatal(err)
	}
	clean, err := readRequestRevision(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(repo, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
			"commit", "-qm", "Nested", "--allow-empty"},
	} {
		if _, err := gitOutput(t.Context(), nested, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(nested, "file.txt"), []byte("contents"), 0600); err != nil {
		t.Fatal(err)
	}

	// The worker controls the nested repository's configuration, and Git
	// would apply it here, outside any sandbox.
	revision, err := readRequestRevision(t.Context(), repo)

	if err == nil || revision.Head != clean.Head {
		t.Fatalf("revision = %+v, err = %v, want HEAD %s with unreadable changes", revision, err, clean.Head)
	}
}
