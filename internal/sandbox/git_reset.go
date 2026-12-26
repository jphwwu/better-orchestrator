package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// wipCommitFile holds the commit the service made as the WIP commit of this
// worktree's branch. Like the merge record, the broker owns it in the
// protected per-worktree Git directory; a worker cannot write there. The
// file stays with the worktree when a restart hands it to the next worker.
const wipCommitFile = "better-orchestrator-wip-commit"

// ErrWIPCommitUnrecorded means the WIP commit was made, but the broker could
// not record it, so neither the worker's next request nor a restarted worker
// can dissolve it: the broker runs the reset only for a recorded commit.
var ErrWIPCommitUnrecorded = errors.New("the WIP commit was made, but the Git broker could not record it, so a later request or a restarted worker " +
	"cannot dissolve it with git reset --soft HEAD~1; it stays the tip of the branch")

// recordWIPCommit remembers the service's WIP commit, replacing the one of an
// earlier cancel or failure: only the commit at the tip can be dissolved.
func (b *gitBroker) recordWIPCommit(commit string) error {
	return replaceMergeFile(filepath.Join(b.metadata.GitDir, wipCommitFile), strings.NewReader(commit+"\n"))
}

// recordedWIPCommit returns the commit the service recorded, or "" when it
// recorded none.
func (b *gitBroker) recordedWIPCommit() (string, error) {
	return RecordedWIPCommit(b.metadata.GitDir)
}

// RecordedWIPCommit reads the broker's WIP record without changing it.
func RecordedWIPCommit(gitDir string) (string, error) {
	file, err := os.OpenFile(filepath.Join(gitDir, wipCommitFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()

	contents, err := io.ReadAll(io.LimitReader(file, 256))
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(string(contents))
	if !objectID.MatchString(commit) {
		return "", nil
	}
	return commit, nil
}

// dissolveWIPCommit runs git reset --soft HEAD~1 for a worker, once and only
// while HEAD is exactly the WIP commit the service recorded: the commit is
// dropped, its changes stay staged and in the files. The commit is
// recognised by its ID, never by its subject, which a worker can write
// itself. Anything else, a later commit included, is refused with exit code
// 1 and changes nothing.
//
// The caller holds index.lock. The branch moves with update-ref, expecting
// the WIP commit, because the broker's profile lets Git write the branch's
// ref and reflog and nothing else; the index and the files stay as they are,
// as a soft reset leaves them.
func (b *gitBroker) dissolveWIPCommit() (int, error) {
	refuse := func(reason string) (int, error) {
		fmt.Fprintf(b.output, "The Git broker refused git reset --soft HEAD~1: %s. It runs only while HEAD is the WIP commit "+
			"the service made on your branch, and then once.\n", reason)
		return 1, nil
	}

	if err := refuseOperationInProgress(b.metadata); err != nil {
		return refuse(err.Error())
	}
	recorded, err := b.recordedWIPCommit()
	if err != nil {
		return 0, fmt.Errorf("read the recorded WIP commit: %w", err)
	}
	head, err := b.commitID("HEAD")
	if err != nil {
		return 0, err
	}
	if recorded == "" || head != recorded {
		return refuse("HEAD is not a WIP commit the service made")
	}

	line, err := b.query([]string{"rev-list", "--parents", "-n", "1", head}, 0)
	if err != nil {
		return 0, err
	}
	commits := strings.Fields(line)
	if len(commits) != 2 || !objectID.MatchString(commits[1]) {
		return refuse("the WIP commit has no single parent to return to")
	}

	code, err := b.run([]string{"update-ref", "-m", "reset: moving to HEAD~1", "refs/heads/" + b.metadata.Branch, commits[1], head}, nil, b.output, b.output)
	if err != nil || code != 0 {
		return code, err
	}

	if err := os.Remove(filepath.Join(b.metadata.GitDir, wipCommitFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("remove the record of the dissolved WIP commit: %w", err)
	}
	return 0, nil
}
