//go:build darwin

package claudecode

import (
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// A read-only worker keeps the network, so another process's secrets must
// not be readable in its sandbox.
func TestReadOnlySandboxKeepsOtherProcessesArgumentsClosed(t *testing.T) {
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile := readOnlySandbox(filepath.Join(directory, "checkout"), filepath.Join(directory, "runtime"),
		filepath.Join(directory, "config.json"), filepath.Join(directory, "projects"))

	sandboxtest.AssertArgumentsClosed(t, profile)
}
