package local

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

func newRepository(t *testing.T, name string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
	return dir
}

func TestRepositoryScopeMatchesWorktreesOfTheSameRepository(t *testing.T) {
	alpha, beta := newRepository(t, "alpha"), newRepository(t, "beta")
	linked := filepath.Join(filepath.Dir(alpha), "alpha-linked")
	gitIn(t, alpha, "worktree", "add", "-q", "-b", "feature", linked)

	scope, err := ResolveRepositoryScope(filepath.Join(alpha, "."))
	if err != nil {
		t.Fatal(err)
	}
	if scope.Name != "alpha" {
		t.Fatalf("scope name = %q", scope.Name)
	}

	for path, want := range map[string]bool{alpha: true, linked: true, beta: false, filepath.Join(alpha, "missing"): false} {
		if got := scope.Contains(core.Worker{Repository: path}); got != want {
			t.Errorf("Contains(%s) = %v, want %v", path, got, want)
		}
	}

	// A recorded worktree identifies its repository without running Git.
	tree := core.Worker{Repository: filepath.Join(filepath.Dir(alpha), "gone"), Worktree: &core.Worktree{CommonDir: filepath.Join(alpha, ".git")}}
	if !scope.Contains(tree) {
		t.Error("a worker whose worktree records the repository's common directory is outside the scope")
	}
}

func TestRepositoryScopeResolvesSubdirectoriesAndRejectsNonRepositories(t *testing.T) {
	alpha := newRepository(t, "alpha")
	nested := filepath.Join(alpha, "pkg")
	if err := os.Mkdir(nested, 0755); err != nil {
		t.Fatal(err)
	}
	scope, err := ResolveRepositoryScope(nested)
	if err != nil || scope.Name != "alpha" {
		t.Fatalf("scope = %+v, error = %v", scope, err)
	}
	if _, err := ResolveRepositoryScope(t.TempDir()); err == nil {
		t.Error("a directory outside any repository resolved to a scope")
	}
	if root := RepositoryRoot(nested); root != alpha {
		t.Errorf("RepositoryRoot = %q, want %q", root, alpha)
	}
	if root := RepositoryRoot(t.TempDir()); root != "" {
		t.Errorf("RepositoryRoot outside a repository = %q", root)
	}
}
