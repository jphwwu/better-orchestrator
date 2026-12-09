//go:build darwin

package claudecode

import (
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
