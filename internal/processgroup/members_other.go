//go:build !darwin

package processgroup

import "errors"

// HasLiveMember cannot list the group here, so an EPERM from the group
// kill keeps its warning.
func HasLiveMember(int) (bool, error) {
	return false, errors.New("process groups are listed only on macOS")
}
