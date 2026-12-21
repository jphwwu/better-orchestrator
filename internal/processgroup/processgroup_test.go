//go:build darwin

package processgroup

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// startGroup starts script as the leader of its own process group, as the
// runtimes start their processes, and reaps it when the test ends.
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
		if live, err := HasLiveMember(pgid); err == nil && !live {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the process group did not exit")
}

func TestGroupKillCountsAnExitedUnreapedLeaderAsDone(t *testing.T) {
	process := startGroup(t, "exit 0")
	waitUntilGroupExited(t, process.Process.Pid)

	if err := Kill(process.Process.Pid); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("kill of an exited group = %v, want done", err)
	}
	if !Gone(process.Process.Pid) {
		t.Fatal("an exited, unreaped group counts as running")
	}
}

func TestGroupKillStillWarnsAboutEPERMFromALiveProcess(t *testing.T) {
	process := startGroup(t, "exec /bin/sleep 60")

	// The kernel refuses the signal for a process that still runs, as for
	// a member that changed its user.
	err := KillResult(syscall.EPERM, process.Process.Pid)
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("EPERM for a live group = %v, want the warning kept", err)
	}
	if Gone(process.Process.Pid) {
		t.Fatal("a running group counts as gone")
	}
}

func TestGroupKillKillsALiveGroup(t *testing.T) {
	process := startGroup(t, "/bin/sleep 60 & exec /bin/sleep 60")

	if err := Kill(process.Process.Pid); err != nil {
		t.Fatal(err)
	}
	waitUntilGroupExited(t, process.Process.Pid)
}

func TestGuardReservesTheGroupAfterItsLeaderExits(t *testing.T) {
	process := exec.Command("/bin/sleep", "60")
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = process.Process.Kill()
		_ = process.Wait()
	})
	group := process.Process.Pid
	lease, exited, err := GuardGroup(group)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = lease.Close()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Error("the guard did not exit during cleanup")
		}
	})
	if err := process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = process.Wait()
	if alive, err := HasLiveMember(group); err != nil || !alive {
		t.Fatalf("group after leader exit = %v, %v; want the live guard holding its number", alive, err)
	}
	// An unexpected loss of the service's lease ends the reserved group.
	_ = lease.Close()
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the guard did not exit after the service's lease closed")
	}
	if !Gone(group) {
		t.Fatal("the reserved group still runs")
	}
}
