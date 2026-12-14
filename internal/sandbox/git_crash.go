package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"golang.org/x/sys/unix"
)

// The broker holds an ordinary Git index lock by linking its marker into
// place. Git works on a separate index and can replace it without changing
// the identity of the outer lock.
const (
	brokerStateDir = "better-orchestrator-git"
	brokerIndex    = brokerStateDir + "/index"
	brokerJournal  = "process.json"
)

type brokerProcess struct {
	Group   int
	Started int64
	// Before is the tip before a Git commit starts, including an unborn tip.
	Before *string
}

type brokerStepState struct {
	dir     string
	process brokerProcess
	// running is set when a child group may still touch the index or refs.
	running error
}

func beginBrokerStep(gitDir string) (*brokerStepState, *os.File, error) {
	dir := filepath.Join(gitDir, brokerStateDir)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, nil, err
	}
	lease, err := lockBrokerState(gitDir)
	if err != nil {
		return nil, nil, err
	}
	state := &brokerStepState{dir: dir}
	fail := func(err error) (*brokerStepState, *os.File, error) {
		return nil, nil, errors.Join(err, unlockBrokerState(lease))
	}
	// A partial setup also belongs to settlement, never to the next step.
	for _, path := range []string{state.marker(), filepath.Join(dir, brokerJournal)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fail(errors.New("the Git broker has an interrupted step to settle"))
		}
	}
	// Recognize a leftover private lock from an older service without
	// claiming it. It may still belong to an older Git broker process.
	if _, err := os.Lstat(state.indexLock() + ".lock"); !errors.Is(err, os.ErrNotExist) {
		return fail(errors.New("the worktree's previous private Git index is locked or inaccessible"))
	}
	marker, err := os.OpenFile(state.marker(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fail(err)
	}
	if err := marker.Close(); err != nil {
		return fail(errors.Join(err, removeBrokerFile(state.marker())))
	}
	if err := os.Link(state.marker(), state.indexLock()); err != nil {
		return fail(errors.Join(fmt.Errorf("lock the worktree index: %w", err), removeBrokerFile(state.marker())))
	}
	return state, lease, nil
}

func lockBrokerState(gitDir string) (*os.File, error) {
	dir, err := os.OpenFile(filepath.Join(gitDir, brokerStateDir), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		dir.Close()
		return nil, fmt.Errorf("the Git broker still holds its worktree state: %w", err)
	}
	return dir, nil
}

// Closing alone leaves the flock in place if a concurrently forked child
// still has the same open file description before its exec.
func unlockBrokerState(lease *os.File) error {
	return errors.Join(unix.Flock(int(lease.Fd()), unix.LOCK_UN), lease.Close())
}

func waitBrokerState(ctx context.Context, gitDir string) (*os.File, error) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		lease, err := lockBrokerState(gitDir)
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return lease, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for the Git broker's worktree state: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

func (s *brokerStepState) marker() string { return filepath.Join(s.dir, "owner") }
func (s *brokerStepState) indexLock() string {
	return filepath.Join(filepath.Dir(s.dir), "index.lock")
}

func (s *brokerStepState) ownsIndexLock() (bool, error) {
	marker, err := os.Lstat(s.marker())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	lock, err := os.Lstat(s.indexLock())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && os.SameFile(marker, lock), err
}

func (s *brokerStepState) releaseIndexLock() error {
	owned, err := s.ownsIndexLock()
	if err != nil || !owned {
		return err
	}
	return removeBrokerFile(s.indexLock())
}

// Keep the journal until all cleanup is complete, including the lock
// release. A restart during recovery can do the same work again.
func (s *brokerStepState) clear() error {
	if err := s.releaseIndexLock(); err != nil {
		return err
	}
	for _, name := range []string{"index.lock", "index", "owner", brokerJournal + ".tmp", brokerJournal} {
		if err := removeBrokerFile(filepath.Join(s.dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func removeBrokerFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Start Git behind a pipe gate. EOF leaves the shell without executing Git,
// so the service can die anywhere before the record is published. exec keeps
// the same process ID, group and start time for Git.
func (s *brokerStepState) run(cmd *exec.Cmd) error {
	if s.running != nil {
		return s.running
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{reader}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	const gate = `IFS= read -r go <&3 && [ "$go" = run ] || exit 1; exec 3<&-; exec "$@"`
	cmd.Args = append([]string{"/bin/sh", "-c", gate, "git-broker", cmd.Path}, cmd.Args[1:]...)
	cmd.Path = "/bin/sh"
	err = cmd.Start()
	reader.Close()
	if err != nil {
		writer.Close()
		return err
	}

	s.process.Group = cmd.Process.Pid
	start, err := processgroup.LeaderStart(s.process.Group)
	if err == nil && start == 0 {
		err = errors.New("the Git broker process has no start time")
	}
	if err == nil {
		s.process.Started = start
		err = s.record()
	}
	if err == nil {
		_, err = writer.WriteString("run\n")
	}
	writer.Close()
	waitErr := cmd.Wait()
	if err != nil {
		return fmt.Errorf("start the recorded Git broker process: %w", err)
	}
	live, err := s.process.running()
	if err != nil || live {
		s.running = errors.Join(fmt.Errorf("the Git broker could not confirm that process group %d ended", s.process.Group), err)
		return s.running
	}
	return waitErr
}

func (s *brokerStepState) record() error {
	path := filepath.Join(s.dir, brokerJournal)
	data, err := json.Marshal(s.process)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (p brokerProcess) running() (bool, error) {
	if processgroup.Gone(p.Group) {
		return false, nil
	}
	start, err := processgroup.LeaderStart(p.Group)
	if err != nil || start != 0 && start != p.Started {
		return false, err
	}
	// A group can still have children after its leader exits.
	live, err := processgroup.HasLiveMember(p.Group)
	return live || err != nil, nil
}

func (p brokerProcess) wait(ctx context.Context) error {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		live, err := p.running()
		if err != nil {
			return fmt.Errorf("check Git broker process group %d: %w", p.Group, err)
		}
		if !live {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the Git broker's previous process group %d still runs: %w", p.Group, ctx.Err())
		case <-tick.C:
		}
	}
}

// SettleGitBroker waits for an interrupted broker step before the service
// hands the worktree to another operation. The recovered broker only reads
// Git state. The service publishes a verified index itself.
func SettleGitBroker(ctx context.Context, checkout string, recorded GitMetadata) error {
	if recorded.GitDir == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, stopRepairLimit)
	defer cancel()
	return settleGitBroker(ctx, recorded.GitDir, func() (*gitBroker, error) {
		metadata, err := WorktreeMetadata(checkout, recorded.CommonDir, recorded.GitDir, recorded.Branch)
		if err != nil {
			return nil, err
		}
		b, err := newGitBroker(ctx, checkout, metadata)
		if err == nil {
			b.profile += "(deny file-write*)\n"
		}
		return b, err
	})
}

func settleGitBroker(ctx context.Context, gitDir string, broker func() (*gitBroker, error)) (err error) {
	dir, err := waitBrokerState(ctx, gitDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlockBrokerState(dir)) }()

	s := brokerStepState{dir: dir.Name()}
	path := filepath.Join(s.dir, brokerJournal)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s.clear() // The crash was before any Git could run.
	}
	if err != nil {
		return fmt.Errorf("read the Git broker's record: %w", err)
	}
	p := &s.process
	if err := json.Unmarshal(data, p); err != nil || p.Group <= 1 || p.Started <= 0 ||
		p.Before != nil && *p.Before != "" && !objectID.MatchString(*p.Before) {
		return fmt.Errorf("the Git broker's process record at %s is damaged", path)
	}
	if err := p.wait(ctx); err != nil {
		return err
	}
	if p.Before != nil {
		if err := s.recoverCommit(broker); err != nil {
			return errors.Join(err, s.releaseIndexLock())
		}
	}
	return s.clear()
}

func (s *brokerStepState) recoverCommit(broker func() (*gitBroker, error)) error {
	b, err := broker()
	if err != nil {
		return fmt.Errorf("check the Git broker's interrupted commit: %w", err)
	}
	ref, err := b.query([]string{"symbolic-ref", "HEAD"}, 0)
	if err != nil || ref != "refs/heads/"+b.metadata.Branch+"\n" {
		return errors.New("could not check the Git broker's interrupted commit on the assigned branch")
	}
	head, err := b.tip()
	if err != nil {
		return fmt.Errorf("check the Git broker's interrupted commit: %w", err)
	}
	if head == *s.process.Before {
		return nil
	}
	diff := []string{"diff-index", "--cached", "--quiet", "--ignore-submodules=none", head}
	if _, err := b.query(diff, 0); err == nil {
		return nil
	}
	owned, err := s.ownsIndexLock()
	if err == nil && owned {
		private := filepath.Join(s.dir, "index")
		b.env = append(b.env, "GIT_INDEX_FILE="+private)
		if _, err := b.query(diff, 0); err == nil {
			if err := os.Rename(private, filepath.Join(b.metadata.GitDir, "index")); err == nil {
				return nil
			}
		}
	}
	return fmt.Errorf("the branch moved to %s during an interrupted Git broker commit and its index could not be recovered. Check git status and restore the index of the commit before trying again", head)
}
