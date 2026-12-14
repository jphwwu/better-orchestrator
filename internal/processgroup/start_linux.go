package processgroup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// LeaderStart returns when the process that leads the group started, in clock
// ticks since the system started, or 0 when no such process exists. See the
// version for macOS.
func LeaderStart(pgid int) (int64, error) {
	line, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pgid))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return statStartTime(string(line))
}
