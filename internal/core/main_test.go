package core

import (
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

// TestMain lets the test binary act as the fake Copilot CLI of the Copilot
// runtime tests; only copilot_real_test.go runs a real Copilot CLI, when asked.
func TestMain(m *testing.M) {
	copilottest.RunIfRequested()
	copilottest.DisableRealCLI()
	os.Exit(m.Run())
}
