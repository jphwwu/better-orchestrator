package mcptools

import (
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

func TestMain(m *testing.M) {
	copilottest.DisableRealCLI()
	// No test of this package reads the user's Keychain or provider accounts.
	os.Setenv("BETTER_ORCHESTRATOR_NO_PROVIDER_QUOTAS", "1")
	os.Exit(m.Run())
}
