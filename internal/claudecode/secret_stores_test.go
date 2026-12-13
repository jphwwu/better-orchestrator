//go:build darwin

package claudecode

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Claude Code signs in through the Keychain, so its profiles deny every
// secret store but the Keychains.
func TestProfilesDenyEverySecretStoreButTheKeychains(t *testing.T) {
	for name, writing := range map[string]bool{"read-only": false, "writing": true} {
		t.Run(name, func(t *testing.T) {
			fixture := sandboxtest.NewSecretStoreFixture(t)
			config := t.TempDir()
			projects := filepath.Join(config, "projects")
			directory := t.TempDir()
			descriptor := worker.Descriptor{ReadDirectories: []string{fixture.Snapshot}, StateDirectories: []string{fixture.State}}

			profile := readOnlySandbox(fixture.Own, directory, config, projects)
			if writing {
				descriptor.Role, descriptor.Repository, descriptor.CommonGitDir = worker.Writing, t.TempDir(), t.TempDir()
				var err error
				if profile, err = writingSandbox(fixture.Own, directory, config, projects, descriptor); err != nil {
					t.Fatal(err)
				}
			}
			secrets, err := secretStoreRules(fixture.Own, directory, descriptor)
			if err != nil {
				t.Fatal(err)
			}

			fixture.AssertSecretStoresDenied(t, profile+secrets, true)
			// A writer's allowed Maven run reads the build credentials; a
			// read-only worker never does, also not through a link.
			fixture.AssertBuildCredentials(t, profile+secrets, writing)
		})
	}
}

// A writer's env file stays unreadable in Claude Code's profile, also when
// it lies in a read directory: only commands the service runs get its
// variables.
func TestWritingProfileDeniesTheEnvFile(t *testing.T) {
	fixture := sandboxtest.NewSecretStoreFixture(t)
	config := t.TempDir()
	projects := filepath.Join(config, "projects")
	directory := t.TempDir()
	envFile := filepath.Join(fixture.Snapshot, "db.env")
	if err := os.WriteFile(envFile, []byte("DB_PASSWORD=env-file-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	descriptor := worker.Descriptor{
		Role: worker.Writing, Repository: t.TempDir(), CommonGitDir: t.TempDir(), ReadDirectories: []string{fixture.Snapshot},
		StateDirectories: []string{fixture.State}, StartAccess: worker.StartAccess{EnvFile: envFile},
	}
	profile, err := writingSandbox(fixture.Own, directory, config, projects, descriptor)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := secretStoreRules(fixture.Own, directory, descriptor)
	if err != nil {
		t.Fatal(err)
	}

	output, err := exec.Command("/usr/bin/sandbox-exec", "-p", profile+secrets, "/bin/cat", envFile).CombinedOutput()
	if err == nil || strings.Contains(string(output), "env-file-secret") {
		t.Fatalf("the env file is readable: %s", output)
	}
	fixture.AssertSecretStoresDenied(t, profile+secrets, true)
}

// Neither the service's environment nor the env block of the user's
// settings brings the SSH agent into a Claude Code worker.
func TestWorkerEnvironmentLeavesOutTheSSHAgent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/private/tmp/agent.sock")
	t.Setenv("SSH_AGENT_PID", "123")
	l := launcher{binary: "/usr/bin/true", directory: t.TempDir(), env: []string{"SSH_AUTH_SOCK=/private/tmp/settings.sock", "KEPT=1"}}

	cmd := l.process(t.Context(), "/usr/bin/true")
	for _, entry := range cmd.Env {
		if strings.HasPrefix(entry, "SSH_AUTH_SOCK=") || strings.HasPrefix(entry, "SSH_AGENT_PID=") {
			t.Errorf("the worker's environment has %s", entry)
		}
	}
	if !slices.Contains(cmd.Env, "KEPT=1") {
		t.Error("the settings' other variables are gone")
	}
}
