//go:build !darwin

package processgroup

import "errors"

// LeaderStart cannot read the start time here.
func LeaderStart(int) (int64, error) {
	return 0, errors.New("process start times are read only on macOS")
}

// HasLiveMember cannot list the group here, so an EPERM from the group
// kill keeps its warning.
func HasLiveMember(int) (bool, error) {
	return false, errors.New("process groups are listed only on macOS")
}
