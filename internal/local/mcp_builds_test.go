package local

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

func TestRunningMCPBuildsIgnoresRecordsLeftAfterProcessExit(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", root)
	stop, err := TrackMCPBuild()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	dead := filepath.Join(root, mcpBuildDirectory, "dead.json")
	if err := os.WriteFile(dead, []byte(`{"pid":1,"build":{"version":"stale"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	live := RunningMCPBuilds(root)
	if len(live) != 1 || live[0].PID != os.Getpid() || live[0].Build != buildinfo.Current() {
		t.Fatalf("running MCP builds = %+v, want the live process only", live)
	}
	stop()
	if live := RunningMCPBuilds(root); len(live) != 0 {
		t.Fatalf("running MCP builds after close = %+v, want none", live)
	}
}
