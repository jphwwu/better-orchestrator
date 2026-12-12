package githubread

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeGH(t *testing.T, script string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_GH", path)
}

func TestReadResolvesRelativeGitHubConfigAgainstServiceDirectory(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", cwd)
	t.Setenv("GH_CONFIG_DIR", "custom")
	t.Setenv("XDG_CONFIG_HOME", "xdg")
	fakeGH(t, `[ "$PWD" = / ]
[ "$GH_CONFIG_DIR" = "$HOME/custom" ]
[ "$XDG_CONFIG_HOME" = "$HOME/xdg" ]
echo '{"data":{"repository":{"nameWithOwner":"org/repo"}}}'`)
	_, err = Read(t.Context(), []string{"org/repo"}, json.RawMessage(`{"operation":"issue_list","repository":"org/repo"}`))
	if err != nil {
		t.Fatal(err)
	}
}

func TestRelativeGitHubConfigDoesNotSuppressUnrelatedText(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GH_CONFIG_DIR", ".")
	fakeGH(t, `echo '{"data":{"repository":{"nameWithOwner":"org/repo","issues":{"nodes":[{"repository":{"nameWithOwner":"org/repo"},"title":"Version 2.0"}]}}}}'`)
	out, err := Read(t.Context(), []string{"org/repo"}, json.RawMessage(`{"operation":"issue_list","repository":"org/repo"}`))
	if err != nil || !strings.Contains(out, "Version 2.0") {
		t.Fatalf("%s, %v", out, err)
	}
}

func TestReadSuppressesCredentialsInAValidResponse(t *testing.T) {
	t.Setenv("GH_TOKEN", "synthetic<token>")
	fakeGH(t, `echo '{"data":{"repository":{"nameWithOwner":"org/repo","issue":{"repository":{"nameWithOwner":"org/repo"},"body":"synthetic<token>"}}}}'`)
	out, err := Read(t.Context(), []string{"org/repo"}, json.RawMessage(`{"operation":"issue_view","repository":"org/repo","number":1}`))
	if err == nil || out != "" {
		t.Fatalf("expected credential refusal; returned %d bytes", len(out))
	}
}

func TestReadRefusesAnIssueTransferredOutsideTheRequestedRepository(t *testing.T) {
	fakeGH(t, `echo '{"data":{"repository":{"nameWithOwner":"org/repo","issue":{"repository":{"nameWithOwner":"private/elsewhere"},"body":"hidden"}}}}'`)
	out, err := Read(t.Context(), []string{"org/repo"}, json.RawMessage(`{"operation":"issue_view","repository":"org/repo","number":1}`))
	if err == nil || out != "" {
		t.Fatal("returned a transferred issue")
	}
}

func TestReadRefusesWorkerOwnedExecutable(t *testing.T) {
	checkout := t.TempDir()
	script := filepath.Join(checkout, "fake")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.Symlink(script, gh); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_GH", gh)
	raw := json.RawMessage(`{"repository":"a/b","operation":"issue_list"}`)
	if _, err := Read(t.Context(), []string{"a/b"}, raw, checkout); err == nil || !strings.Contains(err.Error(), "outside the worker") {
		t.Fatalf("expected executable refusal, got %v", err)
	}
}

func TestReadIssueRunsOnlyARepositoryScopedQuery(t *testing.T) {
	t.Setenv("GH_TOKEN", "test-token-for-host")
	fakeGH(t, `[ "$PWD" = / ]
[ "$GH_TOKEN" = test-token-for-host ]
[ "$*" = "api graphql --hostname github.com --input -" ]
payload=$(cat)
case "$payload" in *'comments('* ) ;; *) exit 1 ;; esac
case "$payload" in *'"number":29'* ) ;; *) exit 1 ;; esac
echo "$GH_TOKEN" >&2
echo '{"data":{"repository":{"nameWithOwner":"Owner/Repo","issue":{"repository":{"nameWithOwner":"Owner/Repo"},"title":"Night run","comments":{"nodes":[{"body":"Read this"}]}}}}}'
`)
	out, err := Read(t.Context(), []string{"owner/repo"}, json.RawMessage(`{"operation":"issue_view","repository":"Owner/Repo","number":29}`))
	if err != nil || !strings.Contains(out, "Read this") || strings.Contains(out, "test-token") {
		t.Fatalf("reply %q, error %v", out, err)
	}
}
