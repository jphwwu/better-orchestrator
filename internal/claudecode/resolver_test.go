//go:build darwin

package claudecode

import (
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestWritingWorkerAllowsOnlyResolverSocket(t *testing.T) {
	checkout := filepath.Join(t.TempDir(), "worktrees", "worker")
	descriptor := worker.Descriptor{Repository: t.TempDir(), CommonGitDir: t.TempDir()}
	profile, err := writingSandbox(checkout, t.TempDir(), t.TempDir(), t.TempDir(), descriptor)
	if err != nil {
		t.Fatal(err)
	}

	sandboxtest.AssertResolverAccess(t, profile)
}
