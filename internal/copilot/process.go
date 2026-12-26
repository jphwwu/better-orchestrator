package copilot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
)

// processFile in a worker's home names the process group of its running
// Copilot, so the next open can wait until it is gone.
const processFile = "copilot-process.pid"

// previousProcessLimit bounds how long an open waits for the worker's
// previous Copilot process to end before it fails. The guard ends that
// process within moments of the service's death; tests shorten the limit.
var previousProcessLimit = 10 * time.Second

// guardProcessGroup starts an identity-checked guard that joins the process
// group and reserves its number until the service dies or releases the lease.
// The service alone holds the write end of the guard's input, which reaches
// EOF when the service dies. Writing a line to the returned lease and
// closing it lets the guard exit without a kill. The commands of Copilot
// outlive that kill, and the guard cannot tell when they ended. So it leaves
// the process's temporary directory closed. Recovery proves the commands
// ended before the service considers removing the directory.
func guardProcessGroup(group int) (*os.File, <-chan struct{}, error) {
	lease, exited, err := processgroup.GuardGroup(group)
	if err != nil {
		return nil, nil, fmt.Errorf("could not start the Copilot CLI process guard: %w", err)
	}
	return lease, exited, nil
}

// releaseGuard lets the guard exit without a kill.
func releaseGuard(lease *os.File) {
	_, _ = lease.WriteString("done\n")
	_ = lease.Close()
}

// processRecord is what processFile holds: the process group, when its leader
// started (processgroup.LeaderStart), and the temporary directory its commands
// are found by.
type processRecord struct {
	group     int
	started   int64
	temporary string
	attempt   string
}

// recordProcess notes the process group of the worker's running Copilot and
// its temporary directory, if it has one.
func recordProcess(home string, group int, temporary string) error {
	return recordOwnedProcess(home, group, temporary, "")
}

func recordOwnedProcess(home string, group int, temporary, attempt string) error {
	started, err := processgroup.LeaderStart(group)
	if err == nil && started == 0 {
		err = errors.New("it has no start time")
	}
	if err == nil {
		if attempt != "" {
			temporary = attempt + ":" + temporary
		}
		err = replaceFile(filepath.Join(home, processFile), fmt.Appendf(nil, "%d %d %s\n", group, started, temporary))
	}
	if err != nil {
		return fmt.Errorf("record the Copilot CLI process: %w", err)
	}
	return nil
}

// forgetProcess removes the note once nothing of that process is left, unless
// a newer process replaced it.
func forgetProcess(home string, record processRecord) {
	if recorded, err := recordedProcess(home); err == nil && recorded == record {
		_ = os.Remove(filepath.Join(home, processFile))
	}
}

// recordedProcess reads the note; a home without one has the zero record. A
// note that cannot be read is an error, since a process may still run.
func recordedProcess(home string) (processRecord, error) {
	path := filepath.Join(home, processFile)
	data, err := readRegularFile(path, 1024)
	if errors.Is(err, fs.ErrNotExist) {
		return processRecord{}, nil
	}
	if err != nil {
		return processRecord{}, fmt.Errorf("read the record of the worker's Copilot CLI process: %w", err)
	}
	var record processRecord
	fields := strings.SplitN(strings.TrimSuffix(string(data), "\n"), " ", 3)
	if len(fields) == 3 {
		record.group, _ = strconv.Atoi(fields[0])
		record.started, _ = strconv.ParseInt(fields[1], 10, 64)
		record.temporary = fields[2]
		if prefix, path, ok := strings.Cut(fields[2], ":"); ok && !filepath.IsAbs(prefix) {
			record.attempt, record.temporary = prefix, path
		}
	}
	parent, err := filepath.EvalSymlinks(temporaryParent())
	if err != nil {
		return processRecord{}, err
	}
	ownTemporary := record.temporary == "" ||
		filepath.Dir(record.temporary) == parent && strings.HasPrefix(filepath.Base(record.temporary), temporaryPrefix)
	if record.group <= 1 || record.started <= 0 || !ownTemporary {
		return processRecord{}, fmt.Errorf("the record of the worker's Copilot CLI process in %s is damaged; remove it once no Copilot CLI process uses this home", path)
	}
	return record, nil
}

// running reports whether something of the recorded group still runs. A
// leader with another start time belongs to another program that got the
// number later. Without its leader a group counts as running as long as any
// member does. Nothing here signals the group.
func (r processRecord) running() bool {
	if r.group == 0 || processgroup.Gone(r.group) {
		return false
	}
	started, err := processgroup.LeaderStart(r.group)
	return err != nil || started == 0 || started == r.started
}

// wait waits until the recorded Copilot has ended, at most
// previousProcessLimit.
func (r processRecord) wait(ctx context.Context) error {
	deadline := time.NewTimer(previousProcessLimit)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for r.running() {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for the worker's previous Copilot CLI process was stopped: %w", ctx.Err())
		case <-deadline.C:
			return fmt.Errorf("the worker's previous Copilot CLI process group %d still runs; try again when it has ended", r.group)
		case <-tick.C:
		}
	}
	return nil
}
