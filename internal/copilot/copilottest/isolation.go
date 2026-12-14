package copilottest

import (
	"os"
	"testing"
)

const binaryEnv = "BETTER_ORCHESTRATOR_COPILOT"

var originalBinary string

// DisableRealCLI keeps test binaries and their child processes from finding
// the owner's Copilot CLI. Fixtures can override this with Install.
func DisableRealCLI() {
	originalBinary = os.Getenv(binaryEnv)
	if err := os.Setenv(binaryEnv, "/nonexistent/copilot"); err != nil {
		panic(err)
	}
}

// RestoreRealCLI restores the configured executable (or lookup on PATH) for
// the duration of a test that has already checked the real CLI opt-in.
func RestoreRealCLI(t *testing.T) {
	t.Helper()
	t.Setenv(binaryEnv, originalBinary)
}
