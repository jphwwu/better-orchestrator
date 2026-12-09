//go:build darwin

package opencode

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// startGroup starts script as the leader of its own process group, as
// startProcess starts OpenCode, and reaps it when the test ends.
func startGroup(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	process := exec.Command("/bin/sh", "-c", script)
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
		_ = process.Wait()
	})
	return process
}

// waitUntilGroupExited waits until every member of the group has exited
// while the leader stays unreaped.
func waitUntilGroupExited(t *testing.T, pgid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if live, err := groupHasLiveMember(pgid); err == nil && !live {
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

func TestGroupKillCountsAnExitedUnreapedLeaderAsDone(t *testing.T) {
	process := startGroup(t, "exit 0")
	waitUntilGroupExited(t, process.Process.Pid)

	if err := killProcessGroup(process.Process.Pid); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("kill of an exited group = %v, want done", err)
	}
}

func TestGroupKillStillWarnsAboutEPERMFromALiveProcess(t *testing.T) {
	process := startGroup(t, "exec /bin/sleep 60")

	// The kernel refuses the signal for a process that still runs, as for
	// a member that changed its user.
	err := groupKillResult(syscall.EPERM, process.Process.Pid)
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("EPERM for a live group = %v, want the warning kept", err)
	}
}

func TestGroupKillKillsALiveGroup(t *testing.T) {
	process := startGroup(t, "/bin/sleep 60 & exec /bin/sleep 60")

	if err := killProcessGroup(process.Process.Pid); err != nil {
		t.Fatal(err)
	}
	waitUntilGroupExited(t, process.Process.Pid)
}
