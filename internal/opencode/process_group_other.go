//go:build !darwin

package opencode

import "errors"

// groupHasLiveMember cannot list the group here, so an EPERM from the group
// kill keeps its warning.
func groupHasLiveMember(int) (bool, error) {
	return false, errors.New("process groups are listed only on macOS")
}
