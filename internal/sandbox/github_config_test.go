package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHubConfigurationAndItsLinkedCredentialsAreSecretStores(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, "alternate")
	if err := os.Mkdir(config, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_CONFIG_DIR", config)
	token := filepath.Join(home, "login")
	if err := os.WriteFile(token, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(token, filepath.Join(config, "hosts.yml")); err != nil {
		t.Fatal(err)
	}
	stores, err := secretStores(home, nil, ReadKeychains)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := SecretStoreRules(stores, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{config, token} {
		path, _ = filepath.EvalSymlinks(path)
		if !strings.Contains(rules, path) {
			t.Errorf("secret store missing %s", path)
		}
	}
}

func TestRelativeGitHubConfigDirectoriesAreDenied(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("GH_CONFIG_DIR", "custom")
	t.Setenv("XDG_CONFIG_HOME", "xdg")
	stores, err := GitHubConfigStores(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rules, err := SecretStoreRules(stores, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"custom", "xdg/gh"} {
		want, err := canonicalPath(filepath.Join(root, dir))
		if err != nil || !strings.Contains(rules, want) {
			t.Errorf("missing denial for %s: %v", dir, err)
		}
	}
}

func TestRuntimeEnvironmentDropsGitHubCLIConfigurationAndTokens(t *testing.T) {
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_CONFIG_DIR", "BETTER_ORCHESTRATOR_GH"} {
		if env := WithoutWorkerCredentials([]string{name + "=host-only"}); len(env) > 0 {
			t.Errorf("%s reached the runtime", name)
		}
	}
}
