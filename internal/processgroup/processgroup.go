// Package processgroup ends and watches the process group a runtime's
// process leads (Setpgid), the same way for every runtime.
package processgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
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
	reader, lease, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("create the guard's input: %w", err)
	}

	guard := exec.Command("/bin/sh", append([]string{"-c", script, name}, arguments...)...)
	guard.Stdin = reader
	guard.Env = []string{"PATH=/usr/bin:/bin"}
	guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
