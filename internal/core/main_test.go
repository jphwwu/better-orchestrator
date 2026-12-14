package core

import (
	"os"
	"runtime"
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

// fatalWithStacks ends a test that waited too long and prints what every
// goroutine does, so a hang of the start can be told from a slow machine.
func fatalWithStacks(t testing.TB, message string) {
	t.Helper()
	stacks := make([]byte, 1<<20)
	stacks = stacks[:runtime.Stack(stacks, true)]
	t.Fatalf("%s\n\n%s", message, stacks)
}
