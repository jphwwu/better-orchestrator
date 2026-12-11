package core

import (
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

// TestMain lets the test binary act as the fake Copilot CLI of the Copilot
// runtime tests; no test runs a real Copilot CLI.
func TestMain(m *testing.M) {
	copilottest.RunIfRequested()
	os.Exit(m.Run())
}
