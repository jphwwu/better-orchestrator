// Package processgroup ends and watches the process group a runtime's
// process leads (Setpgid), the same way for every runtime.
package processgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// Kill kills every process of the group pgid leads. It returns
// os.ErrProcessDone when nothing in the group runs any more.
func Kill(pgid int) error {
	return KillResult(syscall.Kill(-pgid, syscall.SIGKILL), pgid)
}

// Gone reports whether nothing of the group pgid led runs any more.
func Gone(pgid int) bool {
	return errors.Is(KillResult(syscall.Kill(-pgid, 0), pgid), os.ErrProcessDone)
}

// Guard starts /bin/sh -c script in a process group of its own, with name
// as $0 and arguments from $1 on. Its standard input is a pipe whose write
// end, the returned lease, only this process holds, so the guard reads EOF
// when this process dies; the script decides what EOF and a line on the
// lease mean. exited closes once the guard ended.
func Guard(script, name string, arguments ...string) (lease *os.File, exited <-chan struct{}, err error) {
	return startGuard(0, script, name, arguments...)
}

// GuardGroup joins the named runtime's group before arming the guard. The
// guard remains a member until the service releases its lease or dies, so
// the group's number cannot be reused while an armed guard can signal it.
func GuardGroup(group int) (*os.File, <-chan struct{}, error) {
	if group <= 1 {
		return nil, nil, fmt.Errorf("invalid guarded process group %d", group)
	}
	started, err := LeaderStart(group)
	if err != nil || started == 0 {
		return nil, nil, fmt.Errorf("could not establish the leader of process group %d: %v", group, err)
	}
	return GuardRecordedGroup(group, started)
}

// GuardRecordedGroup reserves a group only if its leader matches the
// caller's recorded birth time before and after the guard joins.
func GuardRecordedGroup(group int, started int64) (*os.File, <-chan struct{}, error) {
	if group <= 1 || started <= 0 {
		return nil, nil, fmt.Errorf("invalid guarded process group %d", group)
	}
	current, err := LeaderStart(group)
	if err != nil || current != started {
		return nil, nil, fmt.Errorf("the leader of process group %d does not match the record: %v", group, err)
	}
	const script = `IFS= read -r ready && [ "$ready" = guard ] || exit 1; IFS= read -r done || kill -KILL -- "-$1"`
	lease, exited, err := startGuard(group, script, "runtime-group-guard", strconv.Itoa(group))
	if err != nil {
		return nil, nil, err
	}
	// An unarmed guard exits without signaling on EOF, including when a
	// different group appeared between the first probe and the join.
	current, err = LeaderStart(group)
	if err == nil && current != started {
		err = errors.New("the group leader changed while the guard joined")
	}
	if err == nil {
		_, err = lease.WriteString("guard\n")
	}
	if err == nil {
		return lease, exited, nil
	}
	_ = lease.Close()
	<-exited
	return nil, nil, fmt.Errorf("could not arm the guard for process group %d: %v", group, err)
}

func startGuard(group int, script, name string, arguments ...string) (lease *os.File, exited <-chan struct{}, err error) {
	reader, lease, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("create the guard's input: %w", err)
	}

	guard := exec.Command("/bin/sh", append([]string{"-c", script, name}, arguments...)...)
	guard.Stdin = reader
	guard.Env = []string{"PATH=/usr/bin:/bin"}
	guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
	if err := guard.Start(); err != nil {
		_ = reader.Close()
		_ = lease.Close()
		return nil, nil, fmt.Errorf("start the guard: %w", err)
	}
	_ = reader.Close()

	done := make(chan struct{})
	go func() {
		_ = guard.Wait()
		close(done)
	}()
	return lease, done, nil
}

// KillResult interprets a signal to a process group. macOS answers EPERM,
// not ESRCH, when the group holds only its exited leader that Wait has not
// reaped yet; nothing is left to kill then. An EPERM while a member still
// runs stays an error, so the caller warns about it.
func KillResult(err error, pgid int) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.ESRCH):
		return os.ErrProcessDone
	case errors.Is(err, syscall.EPERM):
		if live, lookupErr := HasLiveMember(pgid); lookupErr == nil && !live {
			return os.ErrProcessDone
		}
	}

	return err
}
