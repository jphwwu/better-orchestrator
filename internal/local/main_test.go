package local

import (
	"fmt"
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"

	"github.com/jphwwu/better-orchestrator/internal/local/statetest"
)

// TestMain keeps every test of this package away from the user's state directory.
func TestMain(m *testing.M) {
	copilottest.DisableRealCLI()
	if len(os.Args) > 1 && os.Args[1] == "app-server" {
		if err := runSnapshotBenchmarkAppServer(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(statetest.Run(m))
}
