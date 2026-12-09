//go:build darwin

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// readOnlyCacheScope is a read-only worker's scope: a checkout and a
// fixture home with caches, both outside the user's temporary directory,
// which the host sandbox hides.
func readOnlyCacheScope(t *testing.T) (Scope, sandboxtest.DependencyCaches) {
	t.Helper()
	root := sandboxtest.HostTempDir(t)
	checkout, home := filepath.Join(root, "checkout"), filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(checkout, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "a.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	caches := sandboxtest.NewDependencyCaches(t, home)
	secret := filepath.Join(home, ".ssh", "id_ed25519")
	if err := os.MkdirAll(filepath.Dir(secret), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte(sandboxtest.SecretStoreMarker), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(caches.Repository, "secret.jar")); err != nil {
		t.Fatal(err)
	}
	return Scope{Checkout: checkout, LookPath: exec.LookPath, DependencyCaches: DependencyCaches(nil)}, caches
}

// The read-only rule is the writer's rule for the caches, alone: every
// command a writer may run in the caches without asking passes, and nothing
// else, not even a read in the checkout.
func TestDependencyCacheCommandAcceptsOnlyTheCacheReads(t *testing.T) {
	scope, caches := readOnlyCacheScope(t)
	for _, command := range []string{
		"unzip -l " + caches.Jar,
		"unzip -p " + caches.GradleJar + " README.txt",
		"javap -c " + caches.Class,
		"javap -cp " + caches.Jar + " " + sandboxtest.FixtureClass,
		"javap 'jar:file:" + caches.Jar + "!/com/example/Fixture.class'",
	} {
		if _, _, err := DependencyCacheCommand(command, scope.Checkout, scope); err != nil {
			t.Errorf("DependencyCacheCommand(%q) = %v, want accepted", command, err)
		}
		if got := Classify(command, scope.Checkout, scope); got != Read {
			t.Errorf("Classify(%q) = %v, want the same rule's read", command, got)
		}
	}

	for _, command := range []string{
		"ls", "cat a.txt", "pwd", "git status", "unzip -l " + caches.Jar + " | head -5",
		"unzip -l " + caches.Jar + " 2>/dev/null", "unzip -l " + caches.Jar + " && ls", "cd sub && unzip -l " + caches.Jar,
		"unzip " + caches.Jar, "unzip -o " + caches.Jar + " -d sub", "unzip -lo " + caches.Jar,
		"unzip -l " + filepath.Join(caches.Repository, "secret.jar"), "unzip -p " + caches.Settings[0],
		"unzip -l ~/.m2/repository/com/example/fixture/1.0/fixture-1.0.jar",
		"unzip -l $HOME/.m2/repository/com/example/fixture/1.0/fixture-1.0.jar",
		"/usr/bin/unzip -l " + caches.Jar, "sh -c 'unzip -l " + caches.Jar + "'", "env unzip -l " + caches.Jar,
		"javap -J-version " + caches.Class, "javap " + sandboxtest.FixtureClass, "javap a.txt",
		"zipinfo " + caches.Jar, "jar tf " + caches.Jar,
	} {
		if _, _, err := DependencyCacheCommand(command, scope.Checkout, scope); err == nil {
			t.Errorf("DependencyCacheCommand(%q) accepted, want refused", command)
		}
	}
	if _, _, err := DependencyCacheCommand("unzip -l "+caches.Jar, filepath.Dir(scope.Checkout), scope); err == nil {
		t.Error("a command outside the checkout was accepted")
	}
}

// The read-only host sandbox runs the accepted commands, reads no secret
// through a link in a cache and writes nothing.
func TestRunDependencyCacheCommandReadsTheCachesAndWritesNothing(t *testing.T) {
	scope, caches := readOnlyCacheScope(t)
	runs := map[string]string{
		"unzip -l " + caches.Jar:                       "com/example/Fixture.class",
		"unzip -p " + caches.GradleJar + " README.txt": sandboxtest.DependencyCacheMarker,
	}
	if _, err := exec.LookPath("javap"); err == nil {
		runs["javap -cp "+caches.Jar+" "+sandboxtest.FixtureClass] = "public class " + sandboxtest.FixtureClass
		runs["javap "+caches.Class] = "public class " + sandboxtest.FixtureClass
	} else {
		t.Log("no javap on PATH; javap is not checked")
	}
	for command, want := range runs {
		run, err := RunDependencyCacheCommand(t.Context(), command, scope.Checkout, scope)
		if err != nil || run.ExitCode != 0 || !strings.Contains(run.Stdout, want) {
			t.Errorf("%s: %v exit %d\n%s\n%s", command, err, run.ExitCode, run.Stdout, run.Stderr)
		}
	}

	if _, err := RunDependencyCacheCommand(t.Context(), "unzip -o "+caches.Jar+" -d "+caches.Repository, scope.Checkout, scope); err == nil {
		t.Error("an extraction ran")
	}
	if _, err := os.Stat(filepath.Join(caches.Repository, "README.txt")); err == nil {
		t.Error("the extraction wrote into the cache")
	}

	// The profile itself writes nothing, reads no secret and starts no other
	// program, whatever the check let through.
	run, err := runReadOnlyArgv(t, scope, "/usr/bin/unzip", "-o", caches.Jar, "-d", caches.Repository)
	if err != nil || run.ExitCode == 0 {
		t.Errorf("an extraction into the cache succeeded in the profile: %v %+v", err, run)
	}
	for _, dir := range []string{caches.Repository, scope.Checkout} {
		if _, err := os.Stat(filepath.Join(dir, "README.txt")); err == nil {
			t.Errorf("the profile let unzip write %s", dir)
		}
	}
	if run, _ := runReadOnlyArgv(t, scope, "/usr/bin/unzip", "-p", filepath.Join(caches.Repository, "secret.jar")); strings.Contains(run.Stdout, sandboxtest.SecretStoreMarker) {
		t.Error("the profile read a secret through a link in a cache")
	}
}

// runReadOnlyArgv runs argv in the read-only host profile without the
// command check.
func runReadOnlyArgv(t *testing.T, scope Scope, argv ...string) (CommandRun, error) {
	t.Helper()
	home, err := filepath.EvalSymlinks(os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	paths := hostPaths{home: home, worktree: scope.Checkout, dir: scope.Checkout, readOnly: true}
	return runInHostProfile(t.Context(), HostCommand{Command: strings.Join(argv, " "), Worktree: scope.Checkout, argv: argv}, paths,
		func(paths hostPaths, tag string) (string, error) {
			return readOnlyHostProfile(paths, argv[0], tag), nil
		})
}
