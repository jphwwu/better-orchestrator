package processgroup

import "golang.org/x/sys/unix"

// zombieState is SZOMB from <sys/proc.h>: the process exited and waits to
// be reaped.
const zombieState = 5

// HasLiveMember reports whether a process of the group has not exited.
func HasLiveMember(pgid int) (bool, error) {
	members, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return false, err
	}

	for _, member := range members {
		if member.Proc.P_stat != zombieState {
			return true, nil
		}
	}
	return false, nil
}

// LeaderStart returns when the process that leads the group started, in
// microseconds since 1970, or 0 when no such process exists. Together with
// the group's number it names the group for good: the kernel gives no new
// process the number of a group that still has a member.
func LeaderStart(pgid int) (int64, error) {
	leaders, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pgid)
	if err != nil || len(leaders) == 0 {
		return 0, err
	}
	started := leaders[0].Proc.P_starttime
	return started.Sec*1_000_000 + int64(started.Usec), nil
}
