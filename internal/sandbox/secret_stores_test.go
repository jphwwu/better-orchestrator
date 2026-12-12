//go:build darwin

package sandbox

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

func resolved(t *testing.T, path string) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSecretStoresListTheStoresTheirLinkTargetsAndTheStateCanonically(t *testing.T) {
	t.Setenv("GH_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	fixture := sandboxtest.NewSecretStoreFixture(t)
	stores, err := SecretStores([]string{fixture.State, ""}, DenyKeychains)
	if err != nil {
		t.Fatal(err)
	}

	home, dotfiles := resolved(t, fixture.Home), resolved(t, fixture.Dotfiles)
	want := map[string]SecretStore{}
	for _, name := range []string{".ssh", ".aws", ".gnupg", ".config/gh", "Library/Application Support/gh", ".docker", ".kube", "Library/Keychains"} {
		want[filepath.Join(home, name)] = SecretStore{}
	}
	want[filepath.Join(home, ".netrc")] = SecretStore{File: true}
	// The store is itself a link; Seatbelt matches its target.
	want[filepath.Join(dotfiles, "git-credentials")] = SecretStore{File: true}
	want[filepath.Join(dotfiles, "id_linked")] = SecretStore{File: true}
	want[filepath.Join(dotfiles, "aws")] = SecretStore{}
	want[filepath.Join(resolved(t, fixture.Deeper), "secret")] = SecretStore{File: true}
	want[resolved(t, fixture.State)] = SecretStore{State: true}

	if len(stores) != len(want) {
		t.Errorf("SecretStores = %+v, want %d stores", stores, len(want))
	}
	for _, store := range stores {
		expected, ok := want[store.Path]
		if !ok {
			t.Errorf("unexpected store %+v", store)
			continue
		}
		if store.File != expected.File || store.State != expected.State {
			t.Errorf("store %s = %+v, want %+v", store.Path, store, expected)
		}
	}

	withoutKeychains, err := SecretStores(nil, ReadKeychains)
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range withoutKeychains {
		if strings.HasSuffix(store.Path, "/Library/Keychains") {
			t.Errorf("ReadKeychains listed %s", store.Path)
		}
	}
}

func TestSecretStoresMatchAStoreThatDoesNotExistYet(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stores, err := SecretStores(nil, DenyKeychains)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(resolved(t, home), ".ssh"); stores[0].Path != want {
		t.Errorf("missing ~/.ssh = %s, want %s", stores[0].Path, want)
	}
}

func TestSecretStoresRefuseAStoreTooLargeToCheckForLinks(t *testing.T) {
	limit := maxSecretStoreEntries
	maxSecretStoreEntries = 10
	t.Cleanup(func() { maxSecretStoreEntries = limit })
	home := t.TempDir()
	t.Setenv("HOME", home)
	cache := filepath.Join(home, ".kube", "cache")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range maxSecretStoreEntries {
		if err := os.WriteFile(filepath.Join(cache, strconv.Itoa(i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := SecretStores(nil, DenyKeychains); err == nil || !strings.Contains(err.Error(), "more than 10 entries") {
		t.Errorf("SecretStores error = %v, want the entry limit", err)
	}
}

func TestSecretStoreRulesDenyEveryStoreButTheWorkersOwnDirectories(t *testing.T) {
	fixture := sandboxtest.NewSecretStoreFixture(t)
	stores, err := SecretStores([]string{fixture.State}, DenyKeychains)
	if err != nil {
		t.Fatal(err)
	}
	// A readable directory that a link in a store leads into, such as a
	// read path that holds the dotfiles, reopens nothing: the store wins.
	readable := []string{fixture.Own, fixture.Snapshot, "/usr/bin", fixture.Dotfiles, filepath.Join(fixture.Dotfiles, "aws")}
	rules, err := SecretStoreRules(stores, readable)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rules, `(allow file-read-data (subpath "/usr/bin"))`) || strings.Contains(rules, "dotfiles\"))\n(allow") {
		t.Errorf("the rules open a readable directory outside the state:\n%s", rules)
	}

	fixture.AssertSecretStoresDenied(t, "(version 1)\n(allow default)\n"+rules, false)
	fixture.AssertBuildCredentials(t, "(version 1)\n(allow default)\n"+rules, true)
}

// A read-only worker's rules also deny the build credentials, directly and
// through links in the checkout and the Maven repository; a writer's do not.
func TestWorkerSecretRulesDenyTheBuildCredentialsToReadOnlyWorkers(t *testing.T) {
	fixture := sandboxtest.NewSecretStoreFixture(t)
	for _, readOnly := range []bool{true, false} {
		rules, err := WorkerSecretRules(WorkerReads{
			StateDirectories: []string{fixture.State}, Readable: []string{fixture.Own, fixture.Snapshot}, Keychains: DenyKeychains, ReadOnly: readOnly,
		})
		if err != nil {
			t.Fatal(err)
		}
		profile := "(version 1)\n(allow default)\n" + rules
		fixture.AssertSecretStoresDenied(t, profile, false)
		fixture.AssertBuildCredentials(t, profile, !readOnly)
	}
}
