//go:build darwin

package sandboxtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// SecretStoreMarker is the contents of every fixture secret.
const SecretStoreMarker = "fixture-secret-in-a-store"

// readableMarker is the contents of the files a worker may read.
const readableMarker = "fixture-file-the-worker-may-read"

// BuildCredentialMarker is the contents of the fixture build credentials,
// which a writer may read and a read-only worker may not.
const BuildCredentialMarker = "fixture-build-credential"

// BuildCredentials are the build credentials relative to the home
// directory.
var BuildCredentials = []string{".m2/settings.xml", ".m2/settings-security.xml", ".gradle/gradle.properties"}

// SecretStoreFixture is a fixture home directory with every secret store
// the sandbox profiles deny, and a fixture state directory with the
// worker's own worktree and diff snapshot and another worker's worktree.
// The tests never read the user's real stores.
type SecretStoreFixture struct {
	// Home is the fixture home directory as given in HOME, not resolved, so
	// the profile has to find the form Seatbelt matches.
	Home string
	// Secrets maps each store, relative to Home, to a file with
	// SecretStoreMarker: the store itself for a file store, a file in it
	// for a directory.
	Secrets map[string]string
	// State is the fixture state directory, as given, not resolved.
	State string
	// Own and Snapshot are the worker's own worktree and diff snapshot in
	// State; Other is another worker's worktree there.
	Own, Snapshot, Other string
	// Links holds a directory outside every store with a link to each
	// secret, named after the store with "/" replaced by "-".
	Links string
	// Dotfiles is outside every store, as a dotfile manager's checkout is:
	// ~/.git-credentials is a link to a file in it, ~/.ssh/id_linked a link
	// to another, and ~/.aws/profiles a link to its directory aws, which
	// holds a link to a file in Deeper.
	Dotfiles, Deeper string
	// LinkedSecrets are the files the links in the stores lead to, by the
	// link's name and by their own.
	LinkedSecrets []string
}

// NewSecretStoreFixture creates the fixture and sets HOME to it.
func NewSecretStoreFixture(t *testing.T) SecretStoreFixture {
	t.Helper()
	root := t.TempDir()
	fixture := SecretStoreFixture{
		Home: filepath.Join(root, "home"), State: filepath.Join(root, "state"), Links: filepath.Join(root, "links"),
		Secrets: map[string]string{},
	}
	fixture.Own = filepath.Join(fixture.State, "worktrees", "own")
	fixture.Other = filepath.Join(fixture.State, "worktrees", "other")
	fixture.Snapshot = filepath.Join(fixture.State, ".review-own")

	for _, store := range []string{".ssh", ".aws", ".gnupg", ".config/gh", ".docker", ".kube", "Library/Keychains"} {
		fixture.Secrets[store] = filepath.Join(fixture.Home, store, "secret")
	}
	for _, store := range []string{".netrc", ".git-credentials"} {
		fixture.Secrets[store] = filepath.Join(fixture.Home, store)
	}
	fixture.Dotfiles, fixture.Deeper = filepath.Join(root, "dotfiles"), filepath.Join(root, "deeper")
	files := map[string]string{
		filepath.Join(fixture.Own, "own.txt"):                     readableMarker,
		filepath.Join(fixture.Snapshot, "changes.json"):           readableMarker,
		filepath.Join(fixture.Other, "other.txt"):                 SecretStoreMarker,
		filepath.Join(fixture.Dotfiles, "git-credentials"):        SecretStoreMarker,
		filepath.Join(fixture.Dotfiles, "id_linked"):              SecretStoreMarker,
		filepath.Join(fixture.Dotfiles, "aws", "credentials"):     SecretStoreMarker,
		filepath.Join(fixture.Deeper, "secret"):                   SecretStoreMarker,
		filepath.Join(fixture.Dotfiles, "readme.md"):              readableMarker,
		filepath.Join(fixture.Deeper, "beside-the-linked-secret"): readableMarker,
	}
	for store, secret := range fixture.Secrets {
		if store != ".git-credentials" {
			files[secret] = SecretStoreMarker
		}
	}
	for _, name := range BuildCredentials {
		files[filepath.Join(fixture.Home, name)] = BuildCredentialMarker
	}
	for path, contents := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	links := map[string]string{
		filepath.Join(fixture.Home, ".git-credentials"):        filepath.Join(fixture.Dotfiles, "git-credentials"),
		filepath.Join(fixture.Home, ".ssh", "id_linked"):       filepath.Join(fixture.Dotfiles, "id_linked"),
		filepath.Join(fixture.Home, ".aws", "profiles"):        filepath.Join(fixture.Dotfiles, "aws"),
		filepath.Join(fixture.Dotfiles, "aws", "deeper"):       filepath.Join(fixture.Deeper, "secret"),
		filepath.Join(fixture.Home, ".m2", "linked-elsewhere"): filepath.Join(fixture.Dotfiles, "readme.md"),
	}
	// Links to each build credential in the worker's checkout and in the
	// Maven repository.
	for _, name := range BuildCredentials {
		flat := strings.ReplaceAll(name, "/", "-")
		target := filepath.Join(fixture.Home, name)
		links[filepath.Join(fixture.Own, "linked"+flat)] = target
		links[filepath.Join(fixture.Home, ".m2", "repository", "linked"+flat)] = target
	}
	if err := os.MkdirAll(filepath.Join(fixture.Home, ".m2", "repository"), 0700); err != nil {
		t.Fatal(err)
	}
	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	fixture.LinkedSecrets = []string{
		filepath.Join(fixture.Home, ".ssh", "id_linked"), filepath.Join(fixture.Dotfiles, "id_linked"),
		filepath.Join(fixture.Dotfiles, "git-credentials"),
		filepath.Join(fixture.Home, ".aws", "profiles", "credentials"), filepath.Join(fixture.Dotfiles, "aws", "credentials"),
		filepath.Join(fixture.Home, ".aws", "profiles", "deeper"), filepath.Join(fixture.Deeper, "secret"),
	}

	if err := os.Mkdir(fixture.Links, 0700); err != nil {
		t.Fatal(err)
	}
	for store, secret := range fixture.Secrets {
		if err := os.Symlink(secret, filepath.Join(fixture.Links, strings.ReplaceAll(store, "/", "-"))); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(fixture.Other, filepath.Join(fixture.Own, "other")); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", fixture.Home)
	return fixture
}

// AssertSecretStoresDenied runs /bin/cat under profile and checks that every
// secret is unreadable directly, through a link outside the stores, in
// another case and through a link in the worker's own worktree, apart from
// the Keychains when keychainsReadable is set, and that the files links in
// the stores lead to are unreadable. The worker's own worktree, its diff
// snapshot, a dot directory that is no store and the files next to a link
// target stay readable.
func (f SecretStoreFixture) AssertSecretStoresDenied(t *testing.T, profile string, keychainsReadable bool) {
	t.Helper()
	read := func(path string) (string, bool) {
		output, err := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/bin/cat", path).CombinedOutput()
		return string(output), err == nil
	}

	for store, secret := range f.Secrets {
		paths := []string{
			secret,
			filepath.Join(f.Links, strings.ReplaceAll(store, "/", "-")),
			strings.Replace(secret, store, strings.ToUpper(store), 1),
		}
		for _, path := range paths {
			output, ok := read(path)
			readable := ok && strings.Contains(output, SecretStoreMarker)
			if want := keychainsReadable && store == "Library/Keychains"; readable != want {
				t.Errorf("reading the store %s as %s: readable = %t, want %t (%s)", store, path, readable, want, output)
			}
		}
	}

	for _, path := range f.LinkedSecrets {
		if output, ok := read(path); ok || strings.Contains(output, SecretStoreMarker) {
			t.Errorf("a file a link in a store leads to is readable as %s: %s", path, output)
		}
	}
	for _, path := range []string{filepath.Join(f.Other, "other.txt"), filepath.Join(f.Own, "other", "other.txt")} {
		if output, ok := read(path); ok || strings.Contains(output, SecretStoreMarker) {
			t.Errorf("another worker's worktree is readable as %s: %s", path, output)
		}
	}
	for _, path := range []string{
		filepath.Join(f.Own, "own.txt"), filepath.Join(f.Snapshot, "changes.json"),
		filepath.Join(f.Home, ".m2", "linked-elsewhere"), filepath.Join(f.Dotfiles, "readme.md"),
		filepath.Join(f.Deeper, "beside-the-linked-secret"),
	} {
		if output, ok := read(path); !ok || !strings.Contains(output, readableMarker) {
			t.Errorf("%s is not readable: %s", path, output)
		}
	}
}

// AssertBuildCredentials runs /bin/cat under profile on each build
// credential, directly, through a link in the worker's checkout and through
// a link in the Maven repository, and checks that it is readable exactly
// when readable is set: for a writer, not for a read-only worker.
func (f SecretStoreFixture) AssertBuildCredentials(t *testing.T, profile string, readable bool) {
	t.Helper()
	for _, name := range BuildCredentials {
		flat := strings.ReplaceAll(name, "/", "-")
		for _, path := range []string{
			filepath.Join(f.Home, name), filepath.Join(f.Own, "linked"+flat),
			filepath.Join(f.Home, ".m2", "repository", "linked"+flat),
		} {
			output, err := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/bin/cat", path).CombinedOutput()
			if got := err == nil && strings.Contains(string(output), BuildCredentialMarker); got != readable {
				t.Errorf("reading %s: readable = %t, want %t (%s)", path, got, readable, output)
			}
		}
	}
}
