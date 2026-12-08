//go:build darwin

package claudecode

import (
	"path/filepath"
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
		})
	}
}
