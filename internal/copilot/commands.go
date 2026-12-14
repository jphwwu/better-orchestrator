package copilot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"syscall"
	"time"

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

// endCommands ends every command Copilot started. When Copilot is gone too,
// it waits for the cleanup of the process and repeats one that failed.
func (c *connection) endCommands() error {
	if c.running() {
		err := endCommands(c.commands)
		if err == nil || c.running() {
			return err
		}
		// Copilot exited meanwhile, and its directory may be gone.
	}
	c.kill()
	return c.finish()
}

// finish ends what the commands of an ended Copilot left running and removes
// its temporary directory and its note. While a command may still run, both
// stay: they are what it is found by.
func (c *connection) finish() error {
	c.finishMu.Lock()
	defer c.finishMu.Unlock()
	if c.finished {
		return nil
	}
	if err := endCommands(c.commands); err != nil {
		return err
	}
	removeTemporary(c.temporary)
	forgetProcess(c.home, c.process.Process.Pid)
	c.finished = true
	return nil
}

// guardLimit bounds how long the next start waits for the guard of a dead
// service to remove the temporary directory.
const guardLimit = 2 * time.Second

// endPreviousProcess waits until the Copilot recorded in home has ended and
// ends the commands it left. The service that started it may have died.
func endPreviousProcess(ctx context.Context, home string) error {
	if err := waitForPreviousProcess(ctx, home); err != nil {
		return err
	}
	record, err := recordedProcess(home)
	if err != nil || record.group == 0 {
		return err
	}
	if err := endLeftCommands(record.temporary); err != nil {
		return err
	}
	forgetProcess(home, record.group)
	return nil
}

// endLeftCommands ends the commands of the sandbox that had the temporary
// directory root. The guard has usually removed the directory by now; the
// kernel judges a path by its name alone, so empty directories in its place do.
func endLeftCommands(root string) error {
	if root == "" || goruntime.GOOS != "darwin" {
		return nil
	}
	for deadline := time.Now().Add(guardLimit); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	if err := makeOwnDirectory(root); err != nil {
		return fmt.Errorf("look for the commands of the worker's previous Copilot CLI process: %w", err)
	}
	for _, name := range []string{writableDirectory, protectedDirectory} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("look for the commands of the worker's previous Copilot CLI process: %w", err)
		}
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

// makeOwnDirectory makes path a directory only this user can open. Others can
// write where it lies, so one of theirs or a link is refused.
func makeOwnDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err == nil || !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !info.IsDir() || !ok || int(owner.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not a directory of this user", path)
	}
	return os.Chmod(path, 0o700)
}
