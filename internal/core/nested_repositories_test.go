package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func TestWritingWorkerBareRepositoryIsQuarantinedAfterToolCallsAndAtTheEnd(t *testing.T) {
	f, tree := startChangesFixture(t)
	quarantined := func(dir string) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(dir, "HEAD")); err == nil {
			t.Errorf("%s still has its HEAD", dir)
		}
		if _, err := os.Lstat(filepath.Join(dir, "HEAD"+sandbox.QuarantineSuffix)); err != nil {
			t.Errorf("%s has no quarantined HEAD: %v", dir, err)
		}
	}

	afterTool := filepath.Join(tree.Path, "after-tool")
	plantBareRepository(t, afterTool)
	f.req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "write", Kind: "exec", Call: "true", Status: "completed"})
	quarantined(afterTool)

	atEnd := filepath.Join(tree.Path, "at-end")
	plantBareRepository(t, atEnd)
	finishChangesFixture(t, f)
	quarantined(atEnd)

	if found := sandbox.NestedRepository(tree.Path); found != "" {
		t.Errorf("nested repository left at %s", found)
	}
}
