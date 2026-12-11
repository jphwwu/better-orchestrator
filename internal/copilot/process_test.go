//go:build darwin

package copilot

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// As TestGroupKillCountsAnExitedUnreapedLeaderAsDone for OpenCode: macOS
// answers EPERM, not ESRCH, for a group that holds only its exited leader,
// which no one reaped yet. Nothing of it runs, so the load need not wait.
func TestPreviousProcessWhoseLeaderExitedUnreapedCountsAsGone(t *testing.T) {
	process := exec.Command("/bin/sh", "-c", "exit 0")
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Wait() })
	waitUntilZombie(t, process.Process.Pid)

	home := t.TempDir()
	recordProcess(home, process.Process.Pid)
	previous := previousProcessLimit
	previousProcessLimit = 3 * time.Second
	t.Cleanup(func() { previousProcessLimit = previous })

	began := time.Now()
	if !previousProcessGone(t.Context(), home) {
		t.Fatal("the exited, unreaped process counts as running")
	}
	if waited := time.Since(began); waited > time.Second {
		t.Fatalf("waited %s for a process that had exited", waited)
	}
}

// waitUntilZombie waits until the process exited and waits to be reaped.
func waitUntilZombie(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		state, err := exec.Command("/bin/ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(state)), "Z") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the process did not exit")
}
