//go:build darwin

package opencode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

func TestProfilesDenyEverySecretStore(t *testing.T) {
	for name, writing := range map[string]bool{"read-only": false, "writing": true} {
		t.Run(name, func(t *testing.T) {
			fixture := sandboxtest.NewSecretStoreFixture(t)
			policy := WorkerPolicy{Checkout: fixture.Own, ReadDirectories: []string{fixture.Snapshot}, StateDirectories: []string{fixture.State}}
			if writing {
				policy.SourceCheckout, policy.CommonGitDir = t.TempDir(), t.TempDir()
			}
			process, err := commandInSandbox(t.Context(), "/usr/bin/true", t.TempDir(), policy, loginFiles{})
			if err != nil {
				t.Fatal(err)
			}

			fixture.AssertSecretStoresDenied(t, process.Args[2], false)
			fixture.AssertBuildCredentials(t, process.Args[2], writing)
		})
	}
}

// A writer's env file stays unreadable in OpenCode's profile, also when it
// lies in a read directory: only commands the service runs get its
// variables.
func TestWritingProfileDeniesTheEnvFile(t *testing.T) {
	fixture := sandboxtest.NewSecretStoreFixture(t)
	envFile := filepath.Join(fixture.Snapshot, "db.env")
	if err := os.WriteFile(envFile, []byte("DB_PASSWORD=env-file-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	policy := WorkerPolicy{
		Checkout: fixture.Own, SourceCheckout: t.TempDir(), CommonGitDir: t.TempDir(), ReadDirectories: []string{fixture.Snapshot},
		StateDirectories: []string{fixture.State}, EnvFile: envFile,
	}
	process, err := commandInSandbox(t.Context(), "/usr/bin/true", t.TempDir(), policy, loginFiles{})
	if err != nil {
		t.Fatal(err)
	}

	output, err := exec.Command("/usr/bin/sandbox-exec", "-p", process.Args[2], "/bin/cat", envFile).CombinedOutput()
	if err == nil || strings.Contains(string(output), "env-file-secret") {
		t.Fatalf("the env file is readable: %s", output)
	}
}

// A writer reads its Git directories even where they lie in the state
// directory, which the profile otherwise denies.
func TestWritingProfileReadsItsGitDirectoriesInTheState(t *testing.T) {
	fixture := sandboxtest.NewSecretStoreFixture(t)
	common := filepath.Join(fixture.State, "repository.git")
	gitDir := filepath.Join(common, "worktrees", "own")
	for _, file := range []string{filepath.Join(common, "config"), filepath.Join(gitDir, "HEAD")} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("git-metadata\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	policy := WorkerPolicy{
		Checkout: fixture.Own, SourceCheckout: t.TempDir(), CommonGitDir: common, StateDirectories: []string{fixture.State},
		Git: sandbox.GitMetadata{CommonDir: common, GitDir: gitDir},
	}
	process, err := commandInSandbox(t.Context(), "/usr/bin/true", t.TempDir(), policy, loginFiles{})
	if err != nil {
		t.Fatal(err)
	}

	for _, file := range []string{filepath.Join(common, "config"), filepath.Join(gitDir, "HEAD")} {
		output, err := exec.Command("/usr/bin/sandbox-exec", "-p", process.Args[2], "/bin/cat", file).CombinedOutput()
		if err != nil || !strings.Contains(string(output), "git-metadata") {
			t.Errorf("the writer cannot read %s: %v %s", file, err, output)
		}
	}
}

func TestWorkerEnvironmentLeavesOutTheSSHAgent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/private/tmp/agent.sock")
	t.Setenv("SSH_AGENT_PID", "123")
	for name, policy := range map[string]WorkerPolicy{
		"read-only": {Checkout: t.TempDir()},
		"writing":   {Checkout: filepath.Join(t.TempDir(), "worktrees", "worker"), SourceCheckout: t.TempDir(), CommonGitDir: t.TempDir()},
	} {
		process, err := commandInSandbox(t.Context(), "/usr/bin/true", t.TempDir(), policy, loginFiles{})
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range process.Env {
			if strings.HasPrefix(entry, "SSH_AUTH_SOCK=") || strings.HasPrefix(entry, "SSH_AGENT_PID=") {
				t.Errorf("the %s worker's environment has %s", name, entry)
			}
		}
	}
}
