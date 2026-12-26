package copilot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"syscall"

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// Copilot starts each command in a process group of its own. A cancel ends the
// foreground command with everything it started, but a background command
// outlives the cancel, and every command outlives a Copilot that was killed
// (measured). The service finds them by what the kernel allows them: a command
// stays in its sandbox, also after it left its group and its parent, and only
// the sandbox of this process may write its temporary directory and not the
// directory next to it. Copilot itself and the guard run outside of the
// sandbox and never match.

// commandsOf finds the commands of the process with the temporary directory
// root. Without Seatbelt there is no writer and nothing to find.
func commandsOf(root string) (*sandbox.ProcessMarker, error) {
	if goruntime.GOOS != "darwin" || root == "" {
		return nil, nil
	}
	marker, err := sandbox.NewProcessMarker(filepath.Join(root, writableDirectory), filepath.Join(root, protectedDirectory))
	if err != nil {
		return nil, fmt.Errorf("mark the commands of the Copilot CLI worker: %w", err)
	}
	return &marker, nil
}

// endCommands ends the commands marker finds. Tests replace it.
var endCommands = func(marker *sandbox.ProcessMarker) error {
	if marker == nil {
		return nil
	}
	if _, err := marker.EndProcesses(nil); err != nil {
		return fmt.Errorf("could not confirm that every command of the Copilot CLI worker ended: %w", err)
	}
	return nil
}

// homeLocks holds a lock per home. The start of the service, a request and a
// removal can clean up after the same process at once, and the first one
// removes what the others would look for commands by.
var homeLocks sync.Map

func lockHome(home string) (unlock func()) {
	lock, _ := homeLocks.LoadOrStore(home, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	return lock.(*sync.Mutex).Unlock
}

// errGitRuns says that a command of the Git tool outlived its Copilot so far.
var errGitRuns = errors.New("a Git command of the worker still runs and may change the worktree")

// finish ends what the commands of an ended Copilot left running and removes
// its temporary directory and its note. While a command may still run, both
// stay, the directory closed: they are what it is found by. They stay for a
// Git step too, which may read its message there; the service calls finish
// again after every request (Session.EndWorkerProcesses).
func (c *connection) finish() error {
	defer lockHome(c.home)()
	if c.finished {
		return nil
	}
	// The note goes only once nothing is left, so another cleanup of the home
	// was here (endPreviousProcess, removeCopilotHome).
	if record, err := recordedProcess(c.home); err == nil && record != c.record {
		// Another cleanup of the home ended the commands. The record of the
		// attempt stays for the next service to settle.
		c.finished = true
		return nil
	}
	if err := endCommands(c.commands); err != nil {
		return err
	}
	if c.gitRuns != nil && c.gitRuns() {
		if c.attempt != nil {
			return errors.Join(errGitRuns, c.attempt.SetOutside(true))
		}
		return errGitRuns
	}
	// Retire the durable record while the sandbox markers are still there.
	// The service collects a retired directory after result delivery.
	if c.attempt != nil {
		if err := c.attempt.ReleaseIfEnded(); err != nil {
			return fmt.Errorf("could not confirm that nothing of the Copilot CLI process runs: %w", err)
		}
	} else {
		removeTemporary(c.temporary)
	}
	forgetProcess(c.home, c.record)
	c.finished = true
	return nil
}

// endPreviousProcess waits until the Copilot recorded in home has ended and
// ends the commands it left. The service that started it may have died.
func endPreviousProcess(ctx context.Context, home string) error {
	record, err := recordedProcess(home)
	if err != nil || record.group == 0 {
		return err
	}
	if err := record.wait(ctx); err != nil {
		return err
	}
	defer lockHome(home)()
	// Another cleanup can have come first, and a new process after it.
	if current, err := recordedProcess(home); err != nil || current != record {
		return err
	}
	if err := confirmPreviousCommands(ctx, home, record); err != nil {
		return err
	}
	forgetProcess(home, record)
	return nil
}

func confirmPreviousCommands(ctx context.Context, home string, record processRecord) error {
	if record.temporary == "" {
		return nil
	}
	state := filepath.Dir(filepath.Dir(home))
	if record.attempt == "" || filepath.Dir(home) != Homes(state) {
		return fmt.Errorf("%s has no proven Copilot CLI ownership; inspect it with lsof +D %q and check the worker's processes before clearing its note", record.temporary, record.temporary)
	}
	return settleTemporary(ctx, runtimeowner.Directory(state, filepath.Base(home)), record.attempt, record.temporary)
}

var settleTemporary = runtimeowner.ConfirmTemporary

// endLeftCommands ends the commands of the sandbox that had the temporary
// directory root, and removes the directory once they have ended. After a
// restart of the Mac it may be gone; the kernel judges a path by its name
// alone, so empty directories in its place do.
func endLeftCommands(root string) error {
	if root == "" || goruntime.GOOS != "darwin" {
		return nil
	}
	if err := ownDirectory(root); err != nil {
		return fmt.Errorf("look for the commands of the worker's previous Copilot CLI process: %w", err)
	}
	marker, err := commandsOf(root)
	if err != nil {
		return err
	}
	if err := endCommands(marker); err != nil {
		return err
	}
	removeTemporary(root)
	return nil
}

// ownDirectory checks that root is a directory of this user, and makes a
// missing one with the directories of the marker. It opens none: a command may
// still run. Others can write where root lies, so one of theirs or a link is
// refused.
func ownDirectory(root string) error {
	info, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.Join(os.Mkdir(root, 0o700),
			os.Mkdir(filepath.Join(root, writableDirectory), 0o700), os.Mkdir(filepath.Join(root, protectedDirectory), 0o700))
	}
	if err != nil {
		return err
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !info.IsDir() || !ok || int(owner.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not a directory of this user", root)
	}
	return nil
}
