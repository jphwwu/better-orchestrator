//go:build darwin

package sandbox

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// cacheScope returns the scope of testScope with fixture caches in a fixture
// home directory, a link in the Maven repository to a secret in ~/.ssh, one
// to ~/.m2/settings.xml and an archive outside the caches.
func cacheScope(t *testing.T) (Scope, string, sandboxtest.DependencyCaches, string) {
	t.Helper()
	scope, checkout := testScope(t)
	home := filepath.Join(filepath.Dir(checkout), "home")
	t.Setenv("HOME", home)
	caches := sandboxtest.NewDependencyCaches(t, home)

	secret := filepath.Join(home, ".ssh", "id_ed25519")
	outside := filepath.Join(filepath.Dir(checkout), "outside", "other.jar")
	for _, file := range []string{secret, outside} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(sandboxtest.SecretStoreMarker), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(caches.Repository, "secret.jar"):   secret,
		filepath.Join(caches.Repository, "settings.jar"): caches.Settings[0],
		filepath.Join(caches.Repository, "outside"):      filepath.Dir(outside),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	scope.DependencyCaches = DependencyCaches(nil)
	return scope, checkout, caches, outside
}

func TestDependencyCachesAreTheResolvedMavenRepositoryAndGradleCaches(t *testing.T) {
	root := resolved(t, t.TempDir())
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	caches := sandboxtest.NewDependencyCaches(t, home)
	if got, want := DependencyCaches(nil), []string{caches.Repository, caches.Gradle}; !reflect.DeepEqual(got, want) {
		t.Errorf("DependencyCaches = %q, want %q", got, want)
	}

	// A repository that is a link, as when it lives on another volume, is
	// granted where it leads.
	elsewhere := filepath.Join(root, "elsewhere")
	if err := os.Rename(caches.Repository, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, caches.Repository); err != nil {
		t.Fatal(err)
	}
	if got := DependencyCaches(nil); len(got) != 2 || got[0] != elsewhere {
		t.Errorf("DependencyCaches with a linked repository = %q, want %s first", got, elsewhere)
	}
}

func TestDependencyCachesLeaveOutACacheThatLeadsToSecretsOrTheHome(t *testing.T) {
	root := resolved(t, t.TempDir())
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "state")
	t.Setenv("HOME", home)
	for _, dir := range []string{filepath.Join(home, ".ssh", "keys"), filepath.Join(home, ".config", "gh"), filepath.Join(state, "worktrees")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}

	for name, target := range map[string]string{
		"a secret store":               filepath.Join(home, ".ssh", "keys"),
		"a directory holding a store":  filepath.Join(home, ".config"),
		"the home directory":           home,
		"the root":                     "/",
		"a state directory":            filepath.Join(state, "worktrees"),
		"a directory holding the home": root,
	} {
		t.Run(name, func(t *testing.T) {
			for _, cache := range []string{filepath.Join(home, ".m2", "repository"), filepath.Join(home, ".gradle", "caches")} {
				if err := os.MkdirAll(filepath.Dir(cache), 0700); err != nil {
					t.Fatal(err)
				}
				_ = os.Remove(cache)
				if err := os.Symlink(target, cache); err != nil {
					t.Fatal(err)
				}
			}
			if got := DependencyCaches([]string{state}); len(got) != 0 {
				t.Errorf("DependencyCaches = %q, want none", got)
			}
		})
	}
}

func TestClassifyListsAndPrintsArchivesInTheDependencyCaches(t *testing.T) {
	scope, checkout, caches, _ := cacheScope(t)
	for _, command := range []string{
		"unzip -l " + caches.Jar,
		"unzip -l " + caches.GradleJar,
		"unzip -p " + caches.Jar + " README.txt",
		"unzip -p " + caches.Jar + " 'com/example/*' README.txt | head -5",
		"unzip -l " + caches.Jar + " 2>/dev/null | grep Fixture",
		"javap " + caches.Class,
		"javap -c -p -constants " + caches.Class,
		"javap -cp " + caches.Jar + " " + sandboxtest.FixtureClass,
		"javap -classpath " + caches.Jar + ":" + caches.Repository + " -v " + sandboxtest.FixtureClass,
		"javap --class-path " + caches.GradleJar + " " + sandboxtest.FixtureClass,
		"javap 'jar:file:" + caches.Jar + "!/com/example/Fixture.class'",
	} {
		if got := Classify(command, checkout, scope); got != Read {
			t.Errorf("Classify(%q) = %v, want read", command, got)
		}
	}
}

func TestClassifyAsksForEveryOtherUnzipAndJavapForm(t *testing.T) {
	scope, checkout, caches, outside := cacheScope(t)
	repository := caches.Repository
	for _, command := range []string{
		// Extraction and other unzip modes.
		"unzip " + caches.Jar,
		"unzip " + caches.Jar + " -d out",
		"unzip -o " + caches.Jar,
		"unzip -d out " + caches.Jar,
		"unzip -c " + caches.Jar,
		"unzip -Z " + caches.Jar,
		// Combined or smuggled options.
		"unzip -lo " + caches.Jar,
		"unzip -pd " + caches.Jar,
		"unzip -l -o " + caches.Jar,
		"unzip -- -l " + caches.Jar,
		"unzip -l -- " + caches.Jar,
		"unzip -p " + caches.Jar + " README.txt -d out",
		"unzip -p " + caches.Jar + " -x README.txt",
		"unzip -l " + caches.Jar + " ''",
		// Archives that are not files in a cache.
		"unzip -l a.txt",
		"unzip -l " + outside,
		"unzip -l " + filepath.Join(repository, "outside", "other.jar"),
		"unzip -l " + filepath.Join(repository, "secret.jar"),
		"unzip -p " + filepath.Join(repository, "settings.jar"),
		"unzip -p " + caches.Settings[0],
		"unzip -p " + caches.Settings[2],
		"unzip -l " + repository + "/com/../com/example/fixture/1.0/fixture-1.0.jar",
		"unzip -l '" + repository + "/com/example/fixture/1.0/*.jar'",
		"unzip -l " + repository + "/com/example/fixture/1.0/fixture-1.0",
		"unzip -l " + repository,
		"unzip -l ~/.m2/repository/com/example/fixture/1.0/fixture-1.0.jar",
		"unzip -l",
		// javap forms that run code, read elsewhere or name no file there.
		"javap " + sandboxtest.FixtureClass,
		"javap -J-javaagent:" + caches.Jar + " " + caches.Class,
		"javap -J-version " + caches.Class,
		"javap @" + caches.Text,
		"javap -cp " + caches.Jar + ":" + outside + " " + sandboxtest.FixtureClass,
		"javap -cp " + caches.Jar + ": " + sandboxtest.FixtureClass,
		"javap -cp " + caches.Jar + " -cp " + outside + " " + sandboxtest.FixtureClass,
		"javap -cp " + caches.Jar,
		"javap --module-path " + repository + " " + sandboxtest.FixtureClass,
		"javap -bootclasspath " + caches.Jar + " " + sandboxtest.FixtureClass,
		"javap --system " + repository + " " + sandboxtest.FixtureClass,
		"javap " + outside,
		"javap a.txt",
		"javap sub/Fixture.class",
		"javap -cp " + caches.Jar + " Fixture.class",
		"javap " + filepath.Join(repository, "secret.jar"),
		"javap 'jar:file:" + outside + "!/com/example/Fixture.class'",
		"javap 'jar:file:" + caches.Jar + "'",
		"javap 'jar:file://host" + caches.Jar + "!/x.class'",
		"javap 'jar:file:" + strings.Replace(caches.Jar, "/com/", "/%63om/", 1) + "!/x.class'",
		"javap 'file:" + caches.Class + "'",
	} {
		if got := Classify(command, checkout, scope); got == Read {
			t.Errorf("Classify(%q) = read, want ask", command)
		}
	}

	// Without dependency caches in the scope nothing there is a read.
	scope.DependencyCaches = nil
	for _, command := range []string{"unzip -l " + caches.Jar, "javap " + caches.Class} {
		if got := Classify(command, checkout, scope); got == Read {
			t.Errorf("Classify(%q) without caches = read, want ask", command)
		}
	}
}

// A read in the caches runs without asking, but unzip stays a program no
// grant can cover, for the caches as for every other path.
func TestUnzipStaysAProgramNoGrantCovers(t *testing.T) {
	scope, checkout, caches, _ := cacheScope(t)
	for _, command := range []string{"unzip -l " + caches.Jar, "unzip a.zip", "unzip -o a.zip -d sub"} {
		if _, err := Grantable(command, checkout, scope); err == nil {
			t.Errorf("Grantable(%q) succeeded, want unzip refused", command)
		}
	}
}
