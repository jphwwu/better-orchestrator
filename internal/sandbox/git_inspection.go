package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// InspectGitOperation reports a pending broker step or Git operation from
// checkout metadata alone. Taking a broker lease or settling a step can
// change the worktree and belongs to the operation that needs to use it.
func InspectGitOperation(gitDir string) (string, error) {
	dir := filepath.Join(gitDir, brokerStateDir)
	info, err := os.Lstat(dir)
	switch {
	case err == nil && info.IsDir():
		data, err := readInspectionFile(filepath.Join(dir, brokerJournal))
		if err != nil {
			return "", err
		}
		if len(data) != 0 {
			var step brokerProcess
			if json.Unmarshal(data, &step) != nil || step.Kind < stagePaths || step.Kind > resetWIP {
				return "Git broker has an unrecognized pending step", nil
			}
			switch step.Kind {
			case commitWIP:
				return "Git broker WIP creation is pending or interrupted", nil
			case resetWIP:
				return "Git broker WIP dissolution is pending or interrupted", nil
			default:
				return "Git broker step is pending or interrupted", nil
			}
		}
		for _, name := range []string{brokerJournal, "owner"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
				return "Git broker step is pending or interrupted", nil
			}
		}
	case err == nil:
		return "", fmt.Errorf("invalid Git broker directory %s", dir)
	case !errors.Is(err, os.ErrNotExist):
		return "", err
	}

	for _, entry := range []struct{ file, reason string }{
		{"index.lock", "Git index is locked"},
		{"index.lock.lock", "Git broker private index is locked"},
		{"sequencer", "Git sequencer is unfinished"},
		{"REBASE_HEAD", "Git rebase is unfinished"},
	} {
		if _, err := os.Lstat(filepath.Join(gitDir, entry.file)); !errors.Is(err, os.ErrNotExist) {
			return entry.reason, err
		}
	}
	operation, err := OperationInProgress(GitMetadata{GitDir: gitDir})
	if operation != "" {
		return "Git " + operation + " is unfinished", nil
	}
	return "", err
}

func readInspectionFile(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid Git record %s", path)
	}
	const limit = 8192
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && len(data) > limit {
		err = fmt.Errorf("Git record %s exceeds inspection limit", path)
	}
	return data, err
}
