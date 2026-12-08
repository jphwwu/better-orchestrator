//go:build darwin

package claudecode

import (
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// TestMain lets the test binary act as a helper process of sandboxtest.
func TestMain(m *testing.M) {
	sandboxtest.RunHelper()
	os.Exit(m.Run())
}
