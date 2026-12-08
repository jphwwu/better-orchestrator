//go:build darwin

package sandbox

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

func TestSecretStoresListTheHomeStoresAndTheStateCanonically(t *testing.T) {
	fixture := sandboxtest.NewSecretStoreFixture(t)
	stores, err := SecretStores([]string{fixture.State, ""})
	if err != nil {
		t.Fatal(err)
	}

	home, err := filepath.EvalSymlinks(fixture.Home)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range []string{".ssh", ".aws", ".gnupg", ".config/gh", ".docker", ".kube", ".netrc", ".git-credentials", "Library/Keychains"} {
		want = append(want, filepath.Join(home, name))
	}
	state, err := filepath.EvalSymlinks(fixture.State)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, state)

	if len(stores) != len(want) {
		t.Fatalf("SecretStores = %+v, want %q", stores, want)
	}
	for i, store := range stores {
		if store.Path != want[i] {
			t.Errorf("store %d = %s, want %s", i, store.Path, want[i])
		}
		if keychains := strings.HasSuffix(want[i], "/Library/Keychains"); store.Keychains != keychains {
			t.Errorf("store %s Keychains = %t, want %t", store.Path, store.Keychains, keychains)
		}
	}
}

func TestSecretStoresMatchAStoreThatDoesNotExistYet(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	stores, err := SecretStores(nil)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if stores[0].Path != filepath.Join(resolved, ".ssh") {
		t.Errorf("missing ~/.ssh = %s, want it below the resolved home %s", stores[0].Path, resolved)
	}
}

func TestSecretStoreRulesDenyEveryStoreButTheWorkersOwnDirectories(t *testing.T) {
	fixture := sandboxtest.NewSecretStoreFixture(t)
	stores, err := SecretStores([]string{fixture.State})
	if err != nil {
		t.Fatal(err)
	}
	rules, err := SecretStoreRules(stores, []string{fixture.Own, fixture.Snapshot, "/usr/bin"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rules, `"/usr/bin"`) {
		t.Errorf("the rules open a readable directory outside every store:\n%s", rules)
	}

	fixture.AssertSecretStoresDenied(t, "(version 1)\n(allow default)\n"+rules, false)
}
