//go:build darwin

package opencode

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// A read-only worker keeps the network, so another process's secrets must
// not be readable in its sandbox.
func TestReadOnlyWorkerKeepsOtherProcessesArgumentsClosed(t *testing.T) {
	process, err := commandInSandbox(t.Context(), "/usr/bin/true", t.TempDir(), WorkerPolicy{Checkout: t.TempDir()}, loginFiles{})
	if err != nil {
		t.Fatal(err)
	}

	sandboxtest.AssertArgumentsClosed(t, process.Args[2])
}
