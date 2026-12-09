package opencode

import (
	"errors"
	"os"
	"syscall"
)

// killProcessGroup kills every process of the group that OpenCode leads. It
// returns os.ErrProcessDone when nothing in the group runs any more.
func killProcessGroup(pgid int) error {
	return groupKillResult(syscall.Kill(-pgid, syscall.SIGKILL), pgid)
}

// groupKillResult interprets the kill of a process group. macOS answers
// EPERM, not ESRCH, when the group holds only its exited leader that Wait has
// not reaped yet; nothing is left to kill then. An EPERM while a member
// still runs stays an error, so the caller warns about it.
func groupKillResult(err error, pgid int) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.ESRCH):
		return os.ErrProcessDone
	case errors.Is(err, syscall.EPERM):
		if live, lookupErr := groupHasLiveMember(pgid); lookupErr == nil && !live {
			return os.ErrProcessDone
		}
	}

	return err
}
