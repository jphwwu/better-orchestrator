package tui

import (
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/local/statetest"
)

// TestMain keeps every test of this package away from the user's state directory.
func TestMain(m *testing.M) {
	// No test of this package reads the user's Keychain or provider accounts.
	os.Setenv("BETTER_ORCHESTRATOR_NO_PROVIDER_QUOTAS", "1")
	os.Exit(statetest.Run(m))
}
