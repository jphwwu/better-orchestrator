package main

import (
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/local/statetest"
)

// TestMain keeps every test of this package away from the user's state
// directory. A hook test starts this binary again with a directory of its own.
func TestMain(m *testing.M) {
	copilottest.DisableRealCLI()
	// No test of this package reads the user's Keychain or provider accounts.
	os.Setenv("BETTER_ORCHESTRATOR_NO_PROVIDER_QUOTAS", "1")
	if os.Getenv(hookTestProcess) != "" {
		os.Exit(m.Run())
	}

	os.Exit(statetest.Run(m))
}
