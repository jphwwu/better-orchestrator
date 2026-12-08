//go:build darwin

package opencode

import (
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

func TestWritingWorkerAllowsOnlyResolverSocket(t *testing.T) {
	checkout := filepath.Join(t.TempDir(), "worktrees", "worker")
	policy := WorkerPolicy{Checkout: checkout, SourceCheckout: t.TempDir(), CommonGitDir: t.TempDir()}
	process, err := commandInSandbox(t.Context(), "/usr/bin/true", t.TempDir(), policy, loginFiles{})
	if err != nil {
		t.Fatal(err)
	}

	sandboxtest.AssertResolverAccess(t, process.Args[2])
}
