//go:build darwin

package opencode

import (
	"testing"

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
		})
	}
}
