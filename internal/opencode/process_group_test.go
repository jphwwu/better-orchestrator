//go:build darwin

package opencode

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
)

// waitUntilGroupExited waits until every member of the group has exited
// while the leader stays unreaped.
func waitUntilGroupExited(t *testing.T, pgid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if live, err := processgroup.HasLiveMember(pgid); err == nil && !live {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the process group did not exit")
}

func TestStoppingASessionWhoseProcessAlreadyExitedGivesNoWarning(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	process := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	session, err := startProcess(ctx, process, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The leader exits, and nothing reaps it before the stop.
	waitUntilGroupExited(t, process.Process.Pid)

	if err := session.StopBackgroundTerminals(); err != nil {
		t.Fatalf("stop after the leader exited = %v, want no warning", err)
	}
}
