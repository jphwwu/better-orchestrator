package local

import (
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/local/statetest"
)

// TestMain keeps every test of this package away from the user's state directory.
func TestMain(m *testing.M) {
	os.Exit(statetest.Run(m))
}
