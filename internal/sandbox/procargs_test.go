//go:build darwin

package sandbox

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

func TestGitBrokerKeepsOtherProcessesArgumentsClosed(t *testing.T) {
	tree := newTestWorktree(t)
	_, profile, err := gitProfile(t.Context(), tree.checkout, tree.metadata)
	if err != nil {
		t.Fatal(err)
	}
	// The broker runs only Git; the test binary takes its place, allowed by
	// rules that grant nothing but running it.
	binary, err := filepath.EvalSymlinks(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	profile += "(allow process-exec* (literal " + strconv.Quote(binary) + "))\n" +
		"(allow file-read-data (literal " + strconv.Quote(binary) + "))\n"

	sandboxtest.AssertArgumentsClosed(t, profile)
}
