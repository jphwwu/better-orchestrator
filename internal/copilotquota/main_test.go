package copilotquota

import (
	"os"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

func TestMain(m *testing.M) {
	copilottest.DisableRealCLI()
	os.Exit(m.Run())
}
