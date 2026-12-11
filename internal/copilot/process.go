package copilot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
)

// processFile in a worker's home names the process group of its running
// Copilot, so the next open can wait until it is gone.
const processFile = "copilot-process.pid"

// previousProcessLimit bounds how long an open that loads the worker's
// stored session waits for the worker's previous Copilot process to end.
// The guard ends it within moments of the service's death; tests shorten
// the limit.
var previousProcessLimit = 10 * time.Second

// guardProcessGroup starts a guard that kills the process group when this
// service dies without ending it, as OpenCode's runtime guard does: the
// service alone holds the write end of the guard's input, which reaches
// EOF when the service dies. Writing a line to the returned lease and
// closing it lets the guard exit without a kill.
func guardProcessGroup(group int) (*os.File, error) {
	reader, lease, err := os.Pipe()
	if err != nil {
		return nil, errors.New("could not create the Copilot CLI process guard")
	}

	guard := exec.Command("/bin/sh", "-c", `IFS= read -r done || kill -KILL -- "-$1"`, "copilot-guard", strconv.Itoa(group))
	guard.Stdin = reader
	guard.Env = []string{"PATH=/usr/bin:/bin"}
	guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := guard.Start(); err != nil {
		_ = reader.Close()
		_ = lease.Close()
		return nil, errors.New("could not start the Copilot CLI process guard")
	}
	_ = reader.Close()
	go func() { _ = guard.Wait() }()
	return lease, nil
}

// releaseGuard lets the guard exit without a kill.
func releaseGuard(lease *os.File) {
	_, _ = lease.WriteString("done\n")
	_ = lease.Close()
}

// recordProcess notes the process group of the worker's running Copilot.
func recordProcess(home string, group int) {
	_ = os.WriteFile(filepath.Join(home, processFile), []byte(strconv.Itoa(group)+"\n"), 0o600)
}

// forgetProcess removes the note once that process group is gone, unless a
// newer process replaced it.
func forgetProcess(home string, group int) {
	path := filepath.Join(home, processFile)
	if recorded, ok := recordedProcess(path); ok && recorded == group {
		_ = os.Remove(path)
	}
}

func recordedProcess(path string) (int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	group, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return group, err == nil && group > 1
}

// previousProcessGone waits until the process group recorded in home has
// no process left, at most previousProcessLimit or until ctx ends, and
// reports whether it is gone. A group that never ran or exited counts as
// gone, also while its exited leader waits to be reaped.
func previousProcessGone(ctx context.Context, home string) bool {
	group, ok := recordedProcess(filepath.Join(home, processFile))
	if !ok {
		return true
	}
	deadline := time.NewTimer(previousProcessLimit)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if processgroup.Gone(group) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-tick.C:
		}
	}
}
