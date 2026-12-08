package opencode

import (
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

func TestShellEvidenceUsesCommandInsteadOfDisplayTitle(t *testing.T) {
	f := newACPFixture(t)
	var update runtime.ToolUpdate
	f.turn.tool = func(u runtime.ToolUpdate) { update = u }
	f.display(t, "execute", "shell", "go test ./...", map[string]any{"command": "echo not a test", "cwd": f.checkout, "background": true})
	if update.Kind != "exec" || update.Call != "echo not a test" || !update.Background || update.Directory != f.checkout {
		t.Fatalf("observed %+v", update)
	}
}
