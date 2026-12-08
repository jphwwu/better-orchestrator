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
	files := map[string]string{
		filepath.Join(fixture.Own, "own.txt"):              readableMarker,
		filepath.Join(fixture.Snapshot, "changes.json"):    readableMarker,
		filepath.Join(fixture.Other, "other.txt"):          SecretStoreMarker,
		filepath.Join(fixture.Home, ".m2", "settings.xml"): readableMarker,
	}
	for _, secret := range fixture.Secrets {
		files[secret] = SecretStoreMarker
	}
	for path, contents := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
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
// the Keychains when keychainsReadable is set. The worker's own worktree,
// its diff snapshot and a dot directory that is no store stay readable.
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

	for _, path := range []string{filepath.Join(f.Other, "other.txt"), filepath.Join(f.Own, "other", "other.txt")} {
		if output, ok := read(path); ok || strings.Contains(output, SecretStoreMarker) {
			t.Errorf("another worker's worktree is readable as %s: %s", path, output)
		}
	}
	for _, path := range []string{
		filepath.Join(f.Own, "own.txt"), filepath.Join(f.Snapshot, "changes.json"), filepath.Join(f.Home, ".m2", "settings.xml"),
	} {
		if output, ok := read(path); !ok || !strings.Contains(output, readableMarker) {
			t.Errorf("%s is not readable: %s", path, output)
		}
	}
}
