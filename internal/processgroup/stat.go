package processgroup

import (
	"errors"
	"strconv"
	"strings"
)

// statStartTime returns the start time in a line of Linux's /proc/PID/stat,
// its field 22. The second field, the program's name in parentheses, can hold
// anything, so the count starts after the last one.
func statStartTime(line string) (int64, error) {
	const afterName = 22 - 3
	end := strings.LastIndexByte(line, ')')
	fields := strings.Fields(line[end+1:])
	if end < 0 || len(fields) <= afterName {
		return 0, errors.New("the process status has no start time")
	}
	started, err := strconv.ParseInt(fields[afterName], 10, 64)
	if err != nil || started <= 0 {
		return 0, errors.New("the process status has no valid start time")
	}
	return started, nil
}
