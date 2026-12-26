package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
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
	Kind    brokerStepKind
	Boot    string
	// Before is the tip before a Git commit starts, including an unborn tip.
	Before *string
	Merge  *brokerMergeRecord
	// WIP identifies an object the broker created before attempting to move
	// the branch. Before also lets older builds repair its index.
	WIP *wipRecord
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

// The step and any repair have ended. Forget them before releasing the
// index lock so a crash during cleanup only has to finish removing files.
func (s *brokerStepState) clear() error {
	if err := removeBrokerFile(filepath.Join(s.dir, brokerJournal)); err != nil {
		return err
	}
	if err := s.releaseIndexLock(); err != nil {
		return err
	}
	for _, name := range []string{"index.lock", "index", "owner", brokerJournal + ".tmp"} {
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
	s.process.Boot = brokerBootStamp()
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
	return writeBrokerRecord(filepath.Join(s.dir, brokerJournal), s.process)
}

func writeBrokerRecord(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(path + ".tmp")
	// Flush the complete replacement before renaming it over the old
	// record. A power loss can leave either version, with valid contents.
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(unix.Fsync(int(dir.Fd())), dir.Close())
}

// On macOS, launchd's start time identifies the boot and stays fixed when
// the wall clock is adjusted later. Linux provides a boot ID directly.
// Where the host hides this information, keep checking the process group.
var brokerBootStamp = sync.OnceValue(func() string {
	switch runtime.GOOS {
	case "darwin":
		if started, err := processgroup.LeaderStart(1); err == nil && started > 0 {
			return strconv.FormatInt(started, 10)
		}
	case "linux":
		data, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
		return strings.TrimSpace(string(data))
	}
	return ""
})

func (p brokerProcess) running() (bool, error) {
	if boot := brokerBootStamp(); p.Boot != "" && boot != "" && boot != p.Boot {
		return false, nil
	}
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
			return nil, fmt.Errorf("restore the checkout at %q on branch %q, then try again: %w", checkout, recorded.Branch, err)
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
		return s.clear() // Git either never ran or was already settled.
	}
	if err != nil {
		return fmt.Errorf("read the Git broker's record: %w", err)
	}
	p := &s.process
	if err := json.Unmarshal(data, p); err != nil || p.Group <= 1 || p.Started <= 0 || p.Kind < 0 || p.Kind > resetWIP ||
		p.Before != nil && *p.Before != "" && !objectID.MatchString(*p.Before) ||
		p.Merge != nil && (!objectID.MatchString(p.Merge.Ours) || !objectID.MatchString(p.Merge.Theirs)) ||
		p.WIP != nil && (p.Kind != commitWIP || p.Before == nil || !p.WIP.valid() || p.WIP.Before != *p.Before) {
		return fmt.Errorf("the Git broker's process record at %s is damaged. Check the index and refs. To release the hold, if no Git runs in this worktree, remove this file", path)
	}
	if err := p.wait(ctx); err != nil {
		return err
	}
	if p.Before != nil || p.Merge != nil {
		if err := s.recoverStep(broker); err != nil {
			return err
		}
	}
	return s.clear()
}

func (s *brokerStepState) recoverStep(broker func() (*gitBroker, error)) error {
	b, err := broker()
	if err != nil {
		return fmt.Errorf("check the Git broker's interrupted step: %w", err)
	}
	ref, err := b.query([]string{"symbolic-ref", "--quiet", "HEAD"}, 0, 1)
	if err != nil {
		return fmt.Errorf("check the Git broker's interrupted step on the assigned branch: %w", err)
	}
	if strings.TrimSpace(ref) != "refs/heads/"+b.metadata.Branch {
		return errors.Join(fmt.Errorf("the Git broker's interrupted step belongs to branch %q. Return the checkout to that branch with git -C %q switch %s, then try again",
			b.metadata.Branch, b.checkout, b.metadata.Branch), s.releaseIndexLock())
	}
	head, err := b.tip()
	if err != nil {
		return fmt.Errorf("check the Git broker's interrupted step: %w", err)
	}
	if s.process.Merge != nil {
		return s.recoverMerge(b, head)
	}
	if head == *s.process.Before {
		return nil
	}
	wip := s.process.WIP
	if wip != nil && (wip.Branch != b.metadata.Branch || wip.Commit != head) {
		if err := b.compareIndex(head); err == nil {
			return nil
		}
		return errors.Join(fmt.Errorf("WIP publication was interrupted and HEAD %s differs from the intended commit %s. "+
			"Inspect git log and git status and restore the index for the current HEAD before retrying", head, wip.Commit), s.releaseIndexLock())
	}
	if err := s.recoverCommitIndex(b, head); err != nil {
		return errors.Join(err, s.releaseIndexLock())
	}
	if wip != nil {
		recovered := *wip
		recovered.Recovered = true
		if err := b.recordWIPCommit(recovered); err != nil {
			return fmt.Errorf("record the recovered WIP commit %s: %w", head, err)
		}
	}
	return nil
}

func (s *brokerStepState) recoverCommitIndex(b *gitBroker, head string) error {
	if err := b.compareIndex(head); err == nil {
		return nil
	}
	owned, err := s.ownsIndexLock()
	if err == nil && owned {
		private := filepath.Join(s.dir, "index")
		looker := *b
		looker.env = append(b.env, "GIT_INDEX_FILE="+private)
		if err := looker.compareIndex(head); err == nil {
			if err := os.Rename(private, filepath.Join(b.metadata.GitDir, "index")); err == nil {
				return nil
			}
		}
	}
	return fmt.Errorf("the branch moved to %s during an interrupted Git broker commit and its index could not be recovered. Check git status and restore the index of the commit before trying again", head)
}
