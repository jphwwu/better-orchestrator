//go:build darwin

package copilot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	if err := recordProcess(home, process.Process.Pid, ""); err != nil {
		t.Fatal(err)
	}
	previous := previousProcessLimit
	previousProcessLimit = 3 * time.Second
	t.Cleanup(func() { previousProcessLimit = previous })

	began := time.Now()
	if err := waitForPreviousProcess(t.Context(), home); err != nil {
		t.Fatalf("the exited, unreaped process counts as running: %v", err)
	}
	if waited := time.Since(began); waited > time.Second {
		t.Fatalf("waited %s for a process that had exited", waited)
	}
}

// groupOf starts a shell command in a process group of its own.
func groupOf(t *testing.T, command string) *exec.Cmd {
	t.Helper()
	process := exec.Command("/bin/sh", "-c", command)
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-process.Process.Pid, syscall.SIGKILL); _ = process.Wait() })
	return process
}

func shortProcessLimit(t *testing.T) {
	previous := previousProcessLimit
	previousProcessLimit = 200 * time.Millisecond
	t.Cleanup(func() { previousProcessLimit = previous })
}

// The number of an ended group can belong to another program later. It is
// neither waited for nor signaled.
func TestProcessGroupWithAnotherStartTimeIsNotThePreviousCopilot(t *testing.T) {
	shortProcessLimit(t)
	home, stranger := t.TempDir(), groupOf(t, "sleep 60")
	if err := recordProcess(home, stranger.Process.Pid, ""); err != nil {
		t.Fatal(err)
	}
	if err := waitForPreviousProcess(t.Context(), home); err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Errorf("the recorded process = %v, want it to count as running", err)
	}

	record, err := recordedProcess(home)
	if err != nil {
		t.Fatal(err)
	}
	earlier := fmt.Sprintf("%d %d \n", record.group, record.started-1)
	if err := os.WriteFile(filepath.Join(home, processFile), []byte(earlier), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := waitForPreviousProcess(t.Context(), home); err != nil {
		t.Errorf("another program with the number = %v", err)
	}
	if !processExists(stranger.Process.Pid) {
		t.Error("the other program was ended")
	}
}

func TestGroupWhoseLeaderExitedStillRunsWhileAChildLives(t *testing.T) {
	shortProcessLimit(t)
	home, process := t.TempDir(), groupOf(t, "sleep 60 & exec sleep 0.5")
	if err := recordProcess(home, process.Process.Pid, ""); err != nil {
		t.Fatal(err)
	}
	_ = process.Wait()
	if err := waitForPreviousProcess(t.Context(), home); err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Errorf("wait = %v, want the child to count as running", err)
	}
}

func TestCanceledWaitForThePreviousProcessSaysSo(t *testing.T) {
	home, process := t.TempDir(), groupOf(t, "sleep 60")
	if err := recordProcess(home, process.Process.Pid, ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitForPreviousProcess(ctx, home); !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "still runs") {
		t.Errorf("wait = %v, want the cancellation", err)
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
