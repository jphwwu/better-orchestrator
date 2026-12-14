//go:build !darwin && !linux

package processgroup

import "errors"

// LeaderStart cannot read the start time here.
func LeaderStart(int) (int64, error) {
	return 0, errors.New("process start times are read only on macOS and Linux")
}
