// Package processgroup ends and watches the process group a runtime's
// process leads (Setpgid), the same way for every runtime.
package processgroup

import (
	"errors"
	"os"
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
