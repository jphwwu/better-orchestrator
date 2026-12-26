package runtimeowner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// gate keeps the runtime from running before the record names it. The shell
// reads the go-ahead from descriptor 3, which only the service holds: if the
// service dies first, the pipe reaches EOF and the shell exits without ever
// executing the runtime. exec keeps the process ID, the group and the start
// time of the process.
const gate = `IFS= read -r go <&3 && [ "$go" = run ] || exit 1; exec 3<&-; exec "$@"`

// Start starts cmd, a runtime process outside the sandbox, as the leader of a
// process group of its own, behind the gate. The record names the group and when
// its leader started before the runtime executes anything. If the identity
// cannot be saved, the process never runs: Start ends the gate and reports the
// error. cmd must not use ExtraFiles. While it runs, Start changes cmd.Path and
// cmd.Args; it puts them back.
func (a *Attempt) Start(cmd *exec.Cmd) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.released {
		return errReleased
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	path, args := cmd.Path, cmd.Args
	cmd.ExtraFiles = []*os.File{reader}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Args = append([]string{"/bin/sh", "-c", gate, "runtime-gate", path}, args[1:]...)
	cmd.Path = "/bin/sh"
	err = cmd.Start()
	// The caller still reads what it asked to run, such as the executable.
	cmd.Path, cmd.Args, cmd.ExtraFiles = path, args, nil
	_ = reader.Close()
	if err != nil {
		_ = writer.Close()
		// Nothing started: the record names nothing that could run.
		return a.dropLocked(err)
	}

	group := cmd.Process.Pid
	started, err := probes.processStart(group)
	if err == nil && started == 0 {
		err = errors.New("the runtime process has no start time")
	}
	if err == nil {
		next := a.record
		next.Group, next.Started, next.Starting = group, started, false
		previous := a.record
		a.record = next
		if err = a.saveLocked(); err != nil {
			a.record = previous
		}
	}
	if err == nil {
		_, err = writer.WriteString("run\n")
	}
	_ = writer.Close()
	if err != nil {
		// The gate exits on EOF without running the runtime. The record stays
		// when it cannot be shown that the shell ended.
		err = fmt.Errorf("record the runtime process before it runs: %w", err)
		if cmd.Process != nil {
			_ = cmd.Wait()
		}
		if alive, aliveErr := probes.groupAlive(group); aliveErr == nil && !alive {
			return a.dropLocked(err)
		}
		return err
	}
	return nil
}

// dropLocked removes the record of an attempt whose process never ran, and
// returns cause. A record that cannot be removed stays and is settled later.
func (a *Attempt) dropLocked(cause error) error {
	if err := a.removeLocked(); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

func (a *Attempt) removeLocked() error {
	path := recordPath(a.dir, a.record.Attempt)
	defer lockPath(path)()
	if a.record.Temporary != nil {
		if err := markEnded(a.dir, a.record); err != nil {
			return err
		}
		a.released = true
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the runtime attempt record: %w", err)
	}
	a.released = true
	return syncDirectory(a.dir)
}

// endGroupLimit bounds how long Settle waits for a group it signaled.
var endGroupLimit = 5 * time.Second
