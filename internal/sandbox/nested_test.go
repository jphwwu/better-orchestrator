package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// The worker can swap a directory for a link between the walk and the
// rename. A rename through "a -> ." must never reach the worktree's own .git
// file, nor anything outside the worktree.
func TestQuarantineNeverMovesTheWorktreesOwnGitFile(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout, outside := filepath.Join(root, "checkout"), filepath.Join(root, "outside")
	for _, dir := range []string{checkout, filepath.Join(outside, ".git")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(checkout, ".git"), []byte("gitdir: /elsewhere\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"a": ".", "b": outside} {
		if err := os.Symlink(target, filepath.Join(checkout, link)); err != nil {
			t.Fatal(err)
		}
	}

	for _, path := range []string{"a/.git", "b/.git"} {
		if _, err := quarantine(checkout, path); err == nil {
			t.Errorf("moved %s through a link", path)
		}
	}
	for _, kept := range []string{filepath.Join(checkout, ".git"), filepath.Join(outside, ".git")} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("%s was moved: %v", kept, err)
		}
	}
}

func TestQuarantineNestedRepositoriesMovesThemOutOfGitsSight(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout, outside := filepath.Join(root, "checkout"), filepath.Join(root, "outside")
	for _, dir := range []string{filepath.Join(checkout, "sub", ".git"), filepath.Join(checkout, "a", "b"), filepath.Join(outside, ".git")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, contents := range map[string]string{
		filepath.Join(checkout, ".git"):                  "gitdir: /elsewhere\n",
		filepath.Join(checkout, "sub", ".git", "config"): "[core]\n",
		filepath.Join(checkout, "a", "b", ".GIT"):        "gitdir: /tmp\n",
	} {
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A link out of the worktree to a repository, here also in a temporary
	// directory, is not followed: the link itself is replaced, the
	// repository it leads to stays.
	if err := os.Symlink(outside, filepath.Join(checkout, "link")); err != nil {
		t.Fatal(err)
	}

	moved, err := QuarantineNestedRepositories(checkout)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(moved)
	if want := []string{"a/b/.GIT", "link", "sub/.git"}; !slices.Equal(moved, want) {
		t.Fatalf("moved %q, want %q", moved, want)
	}
	if found := NestedRepository(checkout); found != "" {
		t.Errorf("nested repository left at %s", found)
	}
	if _, err := os.Stat(filepath.Join(checkout, "sub", ".git"+QuarantineSuffix, "config")); err != nil {
		t.Errorf("the quarantined repository is gone: %v", err)
	}
	for _, kept := range []string{filepath.Join(checkout, ".git"), filepath.Join(outside, ".git")} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s was moved: %v", kept, err)
		}
	}
}

func TestQuarantineChecksSiblingsAfterDirectoryError(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(checkout, "a")
	if err := os.Mkdir(blocked, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(blocked, 0700)
	if err := os.MkdirAll(filepath.Join(checkout, "z", ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	moved, err := QuarantineNestedRepositories(checkout)
	if err == nil || !slices.Contains(moved, "z/.git") {
		t.Fatalf("moved %v, error %v", moved, err)
	}
}

func TestQuarantineReturnsPermanentLookupErrors(t *testing.T) {
	checkout := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := quarantine(checkout, "file/.git")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("missing lookup error")
		}
	case <-time.After(time.Second):
		t.Fatal("quarantine did not return the lookup error")
	}
}

// plantBareRepository creates in dir the layout Git takes for a repository
// although no entry is named .git, with an fsmonitor that touches marker.
func plantBareRepository(t *testing.T, dir, marker string) {
	t.Helper()
	config := "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = .\n" +
		"\tfsmonitor = \"touch " + marker + "; false\"\n"
	writeLayout(t, dir, map[string]string{"HEAD": "ref: refs/heads/main\n", "config": config, "objects/": "", "refs/": ""})
}

// gitStatusIn runs git status in dir the way a shell prompt would, without
// the user's own configuration.
func gitStatusIn(t *testing.T, dir string) {
	t.Helper()
	status := exec.Command("git", "status", "--porcelain")
	status.Dir = dir
	status.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	_ = status.Run()
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	if output, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
}

func TestQuarantineNestedRepositoriesNeutralizesRepositoriesInsideAMovedGitDirectory(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout, marker := filepath.Join(root, "checkout"), filepath.Join(root, "ran")
	gitInit(t, checkout)
	gitInit(t, filepath.Join(checkout, "sub"))
	module := filepath.Join(checkout, "sub", ".git", "modules", "x")
	plantBareRepository(t, module, marker)

	moved, err := QuarantineNestedRepositories(checkout)

	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sub/.git"}; !slices.Equal(moved, want) {
		t.Fatalf("moved %q, want %q", moved, want)
	}
	if found := NestedRepository(checkout); found != "" {
		t.Errorf("nested repository left at %s after one pass", found)
	}
	quarantined := filepath.Join(checkout, "sub", ".git"+QuarantineSuffix)
	for _, head := range []string{filepath.Join(quarantined, "HEAD"+QuarantineSuffix), filepath.Join(quarantined, "modules", "x", "HEAD"+QuarantineSuffix)} {
		if _, err := os.Stat(head); err != nil {
			t.Errorf("HEAD not moved aside: %v", err)
		}
	}
	gitStatusIn(t, filepath.Join(quarantined, "modules", "x"))
	if _, err := os.Stat(marker); err == nil {
		t.Error("git status in the repository inside the quarantined .git still ran the worker's fsmonitor")
	}
}

func TestQuarantineNestedRepositoriesNeutralizesABareLayout(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout, marker := filepath.Join(root, "checkout"), filepath.Join(root, "ran")
	gitInit(t, checkout)
	sub := filepath.Join(checkout, "sub")
	plantBareRepository(t, sub, marker)
	// The fixture is what the worker would plant: Git takes it for a
	// repository and runs its fsmonitor.
	gitStatusIn(t, sub)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the planted repository did not run its fsmonitor, so the fixture proves nothing: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if found := NestedRepository(checkout); found != sub {
		t.Fatalf("NestedRepository = %q, want %q", found, sub)
	}

	moved, err := QuarantineNestedRepositories(checkout)

	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"sub/HEAD"}; !slices.Equal(moved, want) {
		t.Fatalf("moved %q, want %q", moved, want)
	}
	if found := NestedRepository(checkout); found != "" {
		t.Errorf("nested repository left at %s", found)
	}
	gitStatusIn(t, sub)
	if _, err := os.Stat(marker); err == nil {
		t.Error("git status in the quarantined directory still ran the worker's fsmonitor")
	}
	if _, err := os.Stat(filepath.Join(sub, "HEAD"+QuarantineSuffix)); err != nil {
		t.Errorf("the quarantined HEAD is gone: %v", err)
	}
}

func TestNestedRepositoryFindsEveryLayoutGitDiscovers(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"objects only":       {"HEAD": "ref: refs/heads/main\n", "objects/": ""},
		"refs only":          {"HEAD": "ref:\trefs/heads/main\n", "refs/": ""},
		"common directory":   {"HEAD": "ref: refs/heads/main\n", "commondir": "../elsewhere\n"},
		"detached HEAD":      {"HEAD": "0123456789abcdef0123456789ABCDEF01234567\n", "objects/": "", "refs/": ""},
		"lower-case HEAD":    {"head": "ref: refs/heads/main\n", "objects/": "", "refs/": ""},
		"symbolic link HEAD": {"HEAD@": "refs/heads/main", "objects/": "", "refs/": ""},
	} {
		t.Run(name, func(t *testing.T) {
			checkout, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(checkout, "a", "b")
			writeLayout(t, dir, files)

			if found := NestedRepository(checkout); found != dir {
				t.Errorf("NestedRepository = %q, want %q", found, dir)
			}
			moved, err := QuarantineNestedRepositories(checkout)
			if err != nil || len(moved) != 1 {
				t.Fatalf("moved %q, error %v", moved, err)
			}
			if found := NestedRepository(checkout); found != "" {
				t.Errorf("nested repository left at %s", found)
			}
		})
	}
}

func TestNestedRepositoryLeavesOrdinaryFoldersAlone(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"only HEAD":              {"HEAD": "ref: refs/heads/main\n"},
		"objects without HEAD":   {"objects/": "", "refs/": "", "config": "[core]\n"},
		"HEAD that is no ref":    {"HEAD": "release notes\n", "objects/": "", "refs/": ""},
		"short object ID":        {"HEAD": "0123456789abcdef\n", "objects/": "", "refs/": ""},
		"ref outside refs":       {"HEAD": "ref: heads/main\n", "objects/": "", "refs/": ""},
		"HEAD directory":         {"HEAD/": "", "objects/": "", "refs/": ""},
		"link HEAD outside refs": {"HEAD@": "../README", "objects/": "", "refs/": ""},
	} {
		t.Run(name, func(t *testing.T) {
			checkout, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeLayout(t, filepath.Join(checkout, "docs"), files)

			if found := NestedRepository(checkout); found != "" {
				t.Errorf("NestedRepository = %q", found)
			}
			moved, err := QuarantineNestedRepositories(checkout)
			if err != nil || len(moved) != 0 {
				t.Errorf("moved %q, error %v", moved, err)
			}
		})
	}
}

// The main checkout's own .git directory has the layout of a repository.
func TestNestedRepositoryIgnoresTheCheckoutsOwnGitDirectory(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitInit(t, checkout)

	if found := NestedRepository(checkout); found != "" {
		t.Errorf("NestedRepository = %q", found)
	}
	if found := EmbeddedRepository(checkout); found != "" {
		t.Errorf("EmbeddedRepository = %q", found)
	}
}

// A real nested repository moved aside still has the bare layout; the same
// pass has to neutralize it, or the next check would find it again.
func TestQuarantinedRepositoryIsNoLongerARepository(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitInit(t, filepath.Join(checkout, "nested"))

	moved, err := QuarantineNestedRepositories(checkout)

	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"nested/.git"}; !slices.Equal(moved, want) {
		t.Fatalf("moved %q, want %q", moved, want)
	}
	if found := NestedRepository(checkout); found != "" {
		t.Errorf("nested repository left at %s", found)
	}
}

func TestEmbeddedRepositoryReportsOnlyTheBareLayout(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A submodule's .git file is not the bare layout.
	writeLayout(t, filepath.Join(checkout, "module"), map[string]string{".git": "gitdir: ../.git/modules/module\n"})
	if found := EmbeddedRepository(checkout); found != "" {
		t.Fatalf("EmbeddedRepository = %q", found)
	}

	dir := filepath.Join(checkout, "sub")
	writeLayout(t, dir, map[string]string{"HEAD": "ref: refs/heads/main\n", "objects/": "", "refs/": ""})
	if found := EmbeddedRepository(checkout); found != dir {
		t.Errorf("EmbeddedRepository = %q, want %q", found, dir)
	}
}

// writeLayout creates files in dir: a name ending in / is a directory, one
// ending in @ a symbolic link to the contents.
func writeLayout(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range files {
		var err error
		switch {
		case strings.HasSuffix(name, "/"):
			err = os.Mkdir(filepath.Join(dir, name), 0700)
		case strings.HasSuffix(name, "@"):
			err = os.Symlink(contents, filepath.Join(dir, strings.TrimSuffix(name, "@")))
		default:
			err = os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// plantRepositoryWithFsmonitor creates in dir a repository with a .git
// directory whose fsmonitor touches marker.
func plantRepositoryWithFsmonitor(t *testing.T, dir, marker string) {
	t.Helper()
	gitInit(t, dir)
	config := exec.Command("git", "-C", dir, "config", "core.fsmonitor", "touch "+marker+"; false")
	if output, err := config.CombinedOutput(); err != nil {
		t.Fatalf("git config: %v: %s", err, output)
	}
}

func TestQuarantineNestedRepositoriesReplacesLinksToRepositoriesOutside(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, outside, marker string) (target string)
	}{
		{"bare layout", func(t *testing.T, outside, marker string) string {
			plantBareRepository(t, outside, marker)
			return outside
		}},
		{"nested .git", func(t *testing.T, outside, marker string) string {
			plantRepositoryWithFsmonitor(t, outside, marker)
			return outside
		}},
		{"subdirectory of a repository", func(t *testing.T, outside, marker string) string {
			plantRepositoryWithFsmonitor(t, outside, marker)
			sub := filepath.Join(outside, "deep", "sub")
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			return sub
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			checkout, marker := filepath.Join(root, "checkout"), filepath.Join(root, "ran")
			gitInit(t, checkout)
			target := tc.plant(t, filepath.Join(root, "outside"), marker)
			link := filepath.Join(checkout, "lib", "sub")
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			// The fixture is what the worker would plant: git status inside
			// the link runs the repository's fsmonitor.
			gitStatusIn(t, link)
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("git status inside the link did not run the fsmonitor, so the fixture proves nothing: %v", err)
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}

			// No writable places: the repository alone decides.
			moved, err := quarantineNestedRepositories(checkout, nil)

			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"lib/sub"}; !slices.Equal(moved, want) {
				t.Fatalf("moved %q, want %q", moved, want)
			}
			if _, err := os.Lstat(link); err == nil {
				t.Fatal("the link to the repository is still there")
			}
			note, err := os.ReadFile(filepath.Join(link+QuarantineSuffix, "README.txt"))
			if err != nil {
				t.Fatalf("no note in place of the link: %v", err)
			}
			if !strings.Contains(string(note), target) {
				t.Errorf("the note %q does not name the link's target %s", note, target)
			}
			if _, err := os.Stat(target); err != nil {
				t.Errorf("the link's target outside the worktree is gone: %v", err)
			}
			gitStatusIn(t, filepath.Dir(link))
			if _, err := os.Stat(marker); err == nil {
				t.Error("git status where the link was still ran the repository's fsmonitor")
			}
		})
	}
}

func TestQuarantineNestedRepositoriesLeavesOtherLinksAlone(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(root, "checkout")
	gitInit(t, checkout)
	ordinary := filepath.Join(root, "outside", "ordinary")
	if err := os.MkdirAll(ordinary, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "shared"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(checkout, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "outside", "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"ordinary": ordinary,
		"inside":   filepath.Join(checkout, "src"),
		"relative": "src",
		"file":     filepath.Join(root, "outside", "file"),
		"dangling": filepath.Join(root, "missing"),
		// The same directory of the checkout, written in other letter case
		// and through the data volume's firmlink.
		"case":     strings.ToUpper(filepath.Join(checkout, "src")),
		"firmlink": filepath.Join("/System/Volumes/Data", checkout, "src"),
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(checkout, name)); err != nil {
			t.Fatal(err)
		}
	}

	moved, err := quarantineNestedRepositories(checkout, []string{filepath.Join(root, "shared")})

	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 0 {
		t.Fatalf("moved %q, want nothing", moved)
	}
	for name, target := range links {
		if got, err := os.Readlink(filepath.Join(checkout, name)); err != nil || got != target {
			t.Errorf("link %s = %q (%v), want it left pointing to %s", name, got, err, target)
		}
	}
}

func TestQuarantineNestedRepositoriesReplacesLinksIntoWritablePlaces(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout, shared := filepath.Join(root, "checkout"), filepath.Join(root, "shared")
	gitInit(t, checkout)
	if err := os.MkdirAll(filepath.Join(shared, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// A dangling link outside the writable place that leads into it.
	if err := os.Symlink(filepath.Join(shared, "missing"), filepath.Join(root, "hop")); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"empty":    filepath.Join(shared, "empty"),
		"dangling": filepath.Join(shared, "missing", "later"),
		"file":     filepath.Join(shared, "file"),
		"through":  filepath.Join(root, "hop", "later"),
		"relative": filepath.Join("..", "shared", "missing"),
		"case":     strings.ToUpper(filepath.Join(shared, "empty")),
		"firmlink": filepath.Join("/System/Volumes/Data", shared, "missing"),
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(checkout, name)); err != nil {
			t.Fatal(err)
		}
	}

	moved, err := quarantineNestedRepositories(checkout, []string{shared})

	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(moved)
	if want := []string{"case", "dangling", "empty", "file", "firmlink", "relative", "through"}; !slices.Equal(moved, want) {
		t.Fatalf("moved %q, want %q", moved, want)
	}
	for name := range links {
		if _, err := os.Lstat(filepath.Join(checkout, name)); err == nil {
			t.Errorf("link %s is still there", name)
		}
	}
	// A repository planted later where the dangling link led is out of
	// reach: git status where the link was finds only the checkout.
	marker := filepath.Join(root, "ran")
	plantBareRepository(t, filepath.Join(shared, "missing", "later"), marker)
	gitStatusIn(t, checkout)
	if _, err := os.Stat(marker); err == nil {
		t.Error("git status in the checkout ran the planted fsmonitor")
	}
}

func TestQuarantineNestedRepositoriesReplacesLinksIntoTheTemporaryDirectories(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(root, "checkout")
	gitInit(t, checkout)
	private := sandboxtest.HostTempDir(t)
	links := map[string]string{
		"private-tmp": private,
		"tmp":         filepath.Join("/tmp", filepath.Base(private), "missing"),
		"temporary":   filepath.Join(os.TempDir(), "bo-missing-for-a-link-test"),
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(checkout, name)); err != nil {
			t.Fatal(err)
		}
	}

	moved, err := QuarantineNestedRepositories(checkout)

	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(moved)
	if want := []string{"private-tmp", "temporary", "tmp"}; !slices.Equal(moved, want) {
		t.Fatalf("moved %q, want %q", moved, want)
	}
}

func TestQuarantineNestedRepositoriesFollowsLinksOnDisk(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout, shared := filepath.Join(root, "checkout"), filepath.Join(root, "x", "shared")
	gitInit(t, checkout)
	ordinary := filepath.Join(root, "x", "ordinary")
	for _, dir := range []string{shared, ordinary, filepath.Join(checkout, "sub")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A link in the writable place that leads somewhere harmless now; any
	// worker can point it at a repository later.
	if err := os.Symlink(ordinary, filepath.Join(shared, "hop")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(shared, "real", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		// A directory in the writable place on the way, left again with
		// "..": any worker can swap it for a link to elsewhere.
		"back": filepath.Join(shared, "real", "deep") + "/../../../ordinary",
		// ".." applies to x/ordinary, where d leads, not to the text: the
		// target is x/shared/later, not checkout/shared/later.
		"d":       ordinary,
		"dotdot":  "d/../shared/later",
		"through": filepath.Join(shared, "hop"),
		// Renamed aside, a link named .git would still lead there.
		"sub/.git": filepath.Join(shared, "evil"),
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(checkout, filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
	}

	moved, err := quarantineNestedRepositories(checkout, []string{shared})

	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(moved)
	if want := []string{"back", "dotdot", "sub/.git", "through"}; !slices.Equal(moved, want) {
		t.Fatalf("moved %q, want %q", moved, want)
	}
	if info, err := os.Lstat(filepath.Join(checkout, "sub", ".git"+QuarantineSuffix, "README.txt")); err != nil || !info.Mode().IsRegular() {
		t.Errorf("the .git link was not replaced by a note: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(checkout, "d")); err != nil {
		t.Errorf("the link to the ordinary directory is gone: %v", err)
	}
}

func TestQuarantineNestedRepositoriesKeepsLinksOfACheckoutReachedThroughTmp(t *testing.T) {
	private := sandboxtest.HostTempDir(t)
	checkout := filepath.Join(private, "checkout")
	gitInit(t, checkout)
	if err := os.MkdirAll(filepath.Join(checkout, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("src", filepath.Join(checkout, "relative")); err != nil {
		t.Fatal(err)
	}
	// /tmp is a link in /, not in a writable place, and the checkout lies
	// in one: neither makes a link inside the checkout one to replace.
	viaTmp := filepath.Join("/tmp", filepath.Base(private), "checkout")
	if err := os.Symlink(filepath.Join(viaTmp, "src"), filepath.Join(checkout, "absolute")); err != nil {
		t.Fatal(err)
	}

	// A path to the checkout through a link in a writable place does not
	// count either: resolving starts at the checkout itself.
	alias := filepath.Join(private, "alias")
	if err := os.Symlink(checkout, alias); err != nil {
		t.Fatal(err)
	}

	// Up and back down along the path to the checkout.
	if err := os.Symlink(filepath.Join("..", "..", filepath.Base(private), "checkout", "src"), filepath.Join(checkout, "around")); err != nil {
		t.Fatal(err)
	}

	moved, err := QuarantineNestedRepositories(viaTmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 0 {
		t.Fatalf("moved %q, want nothing", moved)
	}
	moved, err = QuarantineNestedRepositories(alias)

	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 0 {
		t.Fatalf("moved %q, want nothing", moved)
	}
}

func TestWorkerWritablePlacesIncludeClaudeCodesProjectsDirectory(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/Users/someone/claude-config")

	places := WorkerWritablePlaces()

	for _, want := range []string{"/private/tmp", "/private/var/tmp", os.TempDir(), "/Users/someone/claude-config/projects"} {
		if !slices.Contains(places, want) {
			t.Errorf("WorkerWritablePlaces() = %q, missing %s", places, want)
		}
	}
}
