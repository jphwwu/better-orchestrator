package opencode

import "golang.org/x/sys/unix"

// zombieState is SZOMB from <sys/proc.h>: the process exited and waits to
// be reaped.
const zombieState = 5

// groupHasLiveMember reports whether a process of the group has not exited.
func groupHasLiveMember(pgid int) (bool, error) {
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
