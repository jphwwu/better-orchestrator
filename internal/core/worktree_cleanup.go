package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const cleanupTimeout = 10 * time.Second

type CleanupPreview struct {
	Path     string   `json:"path"`
	Branch   string   `json:"branch"`
	Head     string   `json:"head,omitempty"`
	Base     string   `json:"base,omitempty"`
	Changes  []string `json:"changes"`
	Unmerged []string `json:"unmerged"`
	Blocked  string   `json:"blocked,omitempty"`
	Token    string   `json:"token,omitempty"`
	// Only a comparison with the committed tree can confirm a clean
	// checkout. An empty list of Git changes alone cannot.
	ContentVerified bool `json:"content_verified,omitempty"`
	// Pending explains an earlier removal that did not finish. It informs and
	// blocks nothing: only a fresh review and acceptance remove the worktree.
	Pending string `json:"pending,omitempty"`
	// Integrated is the commit of origin/main that holds the work of a branch
	// that moved beyond its base. Only a close looks for it. notMerged says why
	// there is none.
	Integrated string `json:"integrated,omitempty"`
	notMerged  string
}

type CleanupResult struct {
	Path    string `json:"path"`
	Branch  string `json:"branch"`
	Warning string `json:"warning,omitempty"`
	// A failed Git removal may already have deleted part of the checkout.
	removalStarted bool
}

type cleanupReview struct {
	run     *workerRun
	worker  Worker
	blocked string
	// running is the one request that may still be active while the worktree
	// is removed: the request that is itself ending the worker's worktree.
	// Archive cleanup leaves it nil, so any active request blocks.
	running *requestRun
	// skipIgnored leaves files that Git ignores out of the changes. Archive
	// cleanup lists them; a close that removes an unchanged worktree does not
	// count them as work, because they are build output and caches.
	skipIgnored bool
	// allowMerged lets commits that origin/main provably holds be removed.
	allowMerged bool
	// beforeRemove, when set, runs once the worktree is locked and inspected
	// again, and keeps the worktree by returning why.
	beforeRemove func(CleanupPreview) string
	// authority says which caller accepted the removal (removalBy…), and
	// deleteBranch whether that caller may also delete the start branch. Both
	// are saved with the acceptance; the zero values are the reviewed cleanup,
	// which keeps the branch.
	authority    string
	deleteBranch bool
}

// ArchivedCleanup uses a fresh review key and reloads history under the caller's
// exclusive session lock on each operation. It does not recover a running service.
type ArchivedCleanup struct {
	stateDir string
	workerID string
	key      string
}

func NewArchivedCleanup(stateDir, workerID string) *ArchivedCleanup {
	return &ArchivedCleanup{stateDir: stateDir, workerID: workerID, key: rand.Text()}
}

func (c *ArchivedCleanup) Preview(ctx context.Context) (CleanupPreview, error) {
	history, err := c.load(ctx)
	if err != nil {
		return CleanupPreview{}, err
	}

	return history.PreviewCleanup(c.workerID)
}

func (c *ArchivedCleanup) Remove(ctx context.Context, token string) (CleanupResult, error) {
	history, err := c.load(ctx)
	if err != nil {
		return CleanupResult{}, err
	}

	return history.RemoveWorktree(c.workerID, token)
}

func (c *ArchivedCleanup) load(ctx context.Context) (*Service, error) {
	history := &Service{
		context: ctx, requestState: newRequestState(c.stateDir), cleanupKey: c.key,
		removing: make(map[string]bool),
	}
	history.backends = newBackends(history)
	history.failedStarts = nil
	if err := history.readHistory(); err != nil {
		return nil, fmt.Errorf("read archive history: %w", err)
	}

	run, err := history.workerLocked(c.workerID)
	if err != nil {
		return nil, err
	}
	history.watchLeftovers()
	worker := run.worker
	if !worker.Closed || worker.Role != writing || worker.Worktree == nil {
		return nil, errors.New("archive cleanup requires a closed worker with an assigned worktree")
	}

	stateDir, err := filepath.EvalSymlinks(c.stateDir)
	if err != nil {
		return nil, err
	}
	// A restart hands a worktree over under its first worker's ID; the owner
	// file, which the preview verifies, names the worker that holds it now.
	if filepath.Base(worker.ID) != worker.ID || worktreeRootOf(worker.Worktree.Path) != filepath.Join(stateDir, "worktrees") {
		return nil, errors.New("archived worktree is outside its recorded session")
	}
	if err := history.restoreWorktreeRemovals(func(_ *workerRun, err error) error { return err }); err != nil {
		return nil, err
	}

	return history, nil
}

func (s *Service) PreviewCleanup(workerID string) (CleanupPreview, error) {
	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()

	review, err := s.cleanupCandidate(workerID)
	if err != nil {
		return CleanupPreview{}, err
	}

	preview, err := s.inspectCleanup(ctx, review.worker)
	if err != nil {
		return CleanupPreview{}, err
	}
	preview.block(review.blocked)
	// Unmerged commits already block removal, but the preview must
	// still distinguish local edits from the contents of those commits.
	if preview.Token != "" || (len(preview.Unmerged) > 0 && len(preview.Changes) == 0 && review.blocked == "") {
		if err := checkRemovalContent(ctx, review.worker.Worktree, preview.Head); err != nil {
			preview.block(err.Error())
		} else {
			preview.ContentVerified = true
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	preview.block(s.recheckCleanupLocked(review))
	if tree := review.worker.Worktree; tree != nil && !s.removing[tree.Path] {
		preview.Pending = s.removalNote(review.worker)
	}
	if preview.Token != "" {
		lock, err := lockWorktreeForCleanup(review.worker.Worktree, 0)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			preview.block(err.Error())
		}
		if lock != nil {
			lock.Close()
		}
	}

	return preview, nil
}

func (p *CleanupPreview) block(reason string) {
	if reason == "" || slices.Contains(strings.Split(p.Blocked, "\n"), reason) {
		return
	}
	if p.Blocked == "" {
		p.Blocked = reason
	} else {
		p.Blocked += "\n" + reason
	}
	p.Token = ""
}

func (s *Service) RemoveWorktree(workerID, token string) (CleanupResult, error) {
	if token == "" {
		return CleanupResult{}, errors.New("review cleanup before removing a worktree")
	}

	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()
	review, err := s.cleanupCandidate(workerID)
	if err != nil {
		return CleanupResult{}, err
	}

	if review.blocked != "" {
		return CleanupResult{}, fmt.Errorf("worktree is no longer eligible: %s", review.blocked)
	}

	return s.removeInspectedWorktree(ctx, review, token)
}

// removeInspectedWorktree removes the worktree of review once nothing else
// uses it: it reserves the removal, takes the exclusive lock, inspects the
// worktree again, compares that inspection with token, the one the caller
// reviewed, and only then removes it. Its refusals begin with "worktree is no
// longer eligible". The caller keeps or deletes the start branch.
func (s *Service) removeInspectedWorktree(ctx context.Context, review cleanupReview, token string) (CleanupResult, error) {
	tree, err := s.reserveRemoval(ctx, review)
	if err != nil {
		return CleanupResult{}, err
	}
	defer s.releaseRemoval(tree.Path)

	return s.removeReservedWorktree(ctx, review, tree, token)
}

func (s *Service) removeReservedWorktree(ctx context.Context, review cleanupReview, tree *Worktree, token string) (CleanupResult, error) {
	workerID := review.worker.ID
	if err := s.settleWorktree(ctx, review.run, review.running); err != nil {
		return CleanupResult{}, fmt.Errorf("worktree is no longer eligible: %w", err)
	}
	if err := verifyCleanupWorktree(ctx, tree, workerID); err != nil {
		return CleanupResult{}, fmt.Errorf("worktree is no longer eligible: %w", err)
	}
	lock, err := lockWorktreeForCleanup(tree, unix.O_CREAT)
	if err != nil {
		return CleanupResult{}, fmt.Errorf("worktree is no longer eligible: %w", err)
	}
	defer lock.Close()

	rechecked, err := s.inspectReview(ctx, review)
	if err != nil {
		return CleanupResult{}, fmt.Errorf("worktree is no longer eligible: %w", err)
	}
	if rechecked.Blocked != "" {
		return CleanupResult{}, fmt.Errorf("worktree is no longer eligible: %s", rechecked.Blocked)
	}
	if rechecked.Token != token {
		return CleanupResult{}, errors.New("worktree changed since preview; review cleanup again")
	}
	if err := checkRemovalContent(ctx, tree, rechecked.Head); err != nil {
		return CleanupResult{}, fmt.Errorf("worktree is no longer eligible: %w", err)
	}
	if review.beforeRemove != nil {
		if reason := review.beforeRemove(rechecked); reason != "" {
			return CleanupResult{}, fmt.Errorf("worktree is no longer eligible: %s", reason)
		}
	}

	// The acceptance is saved before any effect. If it cannot be saved, nothing runs.
	accepted, err := newRemovalAcceptance(ctx, review, tree, rechecked, token)
	if err != nil {
		return CleanupResult{}, err
	}
	record := worktreeRemoval{Worktree: *tree, Accepted: accepted}
	// Merged work loses its worktree only together with its branch, so the
	// branch deletion must be possible before anything is accepted.
	if record.Accepted.Integrated != "" {
		if reason := mergedBranchRefusal(ctx, review.worker.Repository, tree, record.Accepted); reason != "" {
			return CleanupResult{}, fmt.Errorf("worktree is no longer eligible: %s", reason)
		}
	}
	// Even a service that predates Checked must leave the branch alone if
	// the process stops here and somebody else removes the checkout.
	preliminary := *record.Accepted
	preliminary.DeleteBranch = false
	if err := s.writeState(worktreeRemovalFilename(workerID), worktreeRemoval{Worktree: *tree, Accepted: &preliminary}); err != nil {
		return CleanupResult{}, fmt.Errorf("record worktree removal: %w", err)
	}

	err = removeWorktreeAt(tree.Path, func() error {
		if err := s.checkMergedUnchanged(ctx, review, tree, record.Accepted); err != nil {
			return err
		}
		if err := verifyCleanupWorktree(ctx, tree, workerID); err != nil {
			return err
		}
		if err := checkRemovalContent(ctx, tree, record.Accepted.Head); err != nil {
			return err
		}
		// The raw revision excludes ignored files. Check them after all
		// slow probes, before recording that a merged checkout is safe.
		if record.Accepted.Integrated != "" {
			files, err := cleanupChanges(ctx, tree.Path, false)
			if err != nil {
				return err
			}
			if len(files) > 0 {
				return errors.New("the checkout holds uncommitted or ignored files")
			}
		}
		if err := cleanupContextError(ctx); err != nil {
			return fmt.Errorf("final worktree check: %w", err)
		}
		if err := s.updateWorktreeRemoval(review.worker, record.Accepted.Operation, func(current *worktreeRemoval) {
			current.Checked = true
			current.Accepted = record.Accepted
		}); err != nil {
			return fmt.Errorf("record final worktree check: %w", err)
		}
		if err := cleanupContextError(ctx); err != nil {
			return fmt.Errorf("before Git worktree removal: %w", err)
		}
		record.Checked = true
		_, err := gitOutput(ctx, tree.CommonDir, "--git-dir=.", "worktree", "remove", "--", tree.Path)
		return err
	})
	if !record.Checked || !worktreeWasRemoved(tree) {
		if err == nil {
			err = errors.New("Cannot confirm worktree removal. Inspect the checkout and its Git registration before retrying cleanup")
		}
		failed := CleanupResult{removalStarted: record.Checked}
		if saveErr := s.updateWorktreeRemoval(review.worker, record.Accepted.Operation, func(current *worktreeRemoval) { current.Failed = true }); saveErr != nil {
			return failed, errors.Join(err, fmt.Errorf("record failed worktree removal: %w", saveErr))
		}
		return failed, err
	}

	s.mu.Lock()
	review.run.markWorktreeRemoved()
	s.mu.Unlock()

	result := CleanupResult{Path: tree.Path, Branch: tree.Branch}
	record.Removed = true
	if saveErr := s.updateWorktreeRemoval(review.worker, record.Accepted.Operation, func(current *worktreeRemoval) { current.Removed = true }); saveErr != nil {
		result.Warning = fmt.Sprintf("Could not record completed removal: %v", saveErr)
		return result, nil
	}
	// The directory and registration are gone, but Git did not finish
	// normally. Leave the branch for a fresh, independent check.
	if err != nil {
		result.Warning = err.Error()
		return result, nil
	}
	if record.Accepted.DeleteBranch {
		if err := s.finishRemovalBranch(ctx, review.worker, record); err != nil {
			result.Warning = err.Error()
		}
	}

	return result, nil
}

func (s *Service) reserveRemoval(ctx context.Context, review cleanupReview) (*Worktree, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.context.Err(); err != nil {
		return nil, err
	}
	if blocker := s.recheckCleanupLocked(review); blocker != "" {
		return nil, fmt.Errorf("worktree is no longer eligible: %s", blocker)
	}

	tree := review.run.worker.Worktree
	if tree == nil {
		return nil, errors.New("worktree is no longer eligible: Checkout is managed outside Better Orchestrator")
	}
	s.removing[tree.Path] = true
	s.active.Add(1)
	return tree, nil
}

func (s *Service) releaseRemoval(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.removing, path)
	s.active.Done()
}

// cleanupBlockerLocked says why the worktree of run cannot be removed now, or
// returns "". The running request, if given, does not count as active work.
func (s *Service) cleanupBlockerLocked(run *workerRun, running *requestRun) string {
	if run.worker.WorktreeRemoved {
		return "Worktree already removed"
	}
	return s.cleanupUseLocked(run, running)
}

func (s *Service) cleanupUseLocked(run *workerRun, running *requestRun) string {
	tree := run.worker.Worktree
	switch {
	case tree == nil:
		return ""
	case s.removing[tree.Path]:
		return "Worktree is being removed"
	case run.worker.Closed && !run.hasStopped():
		return "The worker is closing"
	case (run.active != nil && run.active != running) || len(run.queue) > 0:
		return "The worker has active or queued work"
	case s.startingFrom[tree.Path] > 0:
		return "Checkout is being used to start a worker"
	}

	for _, other := range s.workers {
		closed := other.worker.Closed && other.hasStopped()
		if other != run && !closed && !other.worker.WorktreeRemoved && other.worker.Repository == tree.Path {
			return "Checkout is used by worker " + other.worker.ID
		}
	}

	return ""
}

func (s *Service) recheckCleanupLocked(review cleanupReview) string {
	current := review.run.worker
	if s.setAside[current.ID] || current.Worktree != review.worker.Worktree || current.WorktreeHandedTo != "" || current.OwnerID != review.worker.OwnerID {
		return "Worker or checkout ownership changed during inspection"
	}
	if current.WorktreeRemoved && !(review.authority == removalByClose && review.worker.WorktreeRemoved) {
		return "Worktree already removed"
	}
	if blocker := s.cleanupUseLocked(review.run, review.running); blocker != "" {
		return blocker
	}
	if review.run.worker.LatestRequestID != review.worker.LatestRequestID {
		return "Worker accepted a request during inspection"
	}

	return ""
}

func (s *Service) cleanupCandidate(workerID string) (cleanupReview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	run, err := s.workerLocked(workerID)
	if err != nil {
		return cleanupReview{}, err
	}
	if s.setAside[workerID] {
		return cleanupReview{}, fmt.Errorf("worker %s was not restored; its worktree stays as it is", workerID)
	}

	return cleanupReview{run: run, worker: run.worker, blocked: s.cleanupBlockerLocked(run, nil)}, nil
}

func (s *Service) inspectCleanup(ctx context.Context, worker Worker) (CleanupPreview, error) {
	return s.inspectCleanupFiles(ctx, worker, false, false)
}

// inspectReview inspects the worktree of review the way review counts files.
func (s *Service) inspectReview(ctx context.Context, review cleanupReview) (CleanupPreview, error) {
	return s.inspectCleanupFiles(ctx, review.worker, review.skipIgnored, review.allowMerged)
}

func (s *Service) inspectCleanupFiles(ctx context.Context, worker Worker, skipIgnored, allowMerged bool) (CleanupPreview, error) {
	tree := worker.Worktree
	preview := CleanupPreview{Path: worker.Repository}
	if tree != nil {
		preview.Path, preview.Branch = tree.Path, tree.Branch
	}

	if worker.WorktreeRemoved {
		preview.Blocked = "Worktree already removed"
		return preview, nil
	}

	if tree != nil {
		if err := verifyCleanupWorktree(ctx, tree, worker.ID); err != nil {
			preview.Blocked = err.Error()
			return preview, nil
		}
	}

	ref, err := symbolicHead(ctx, preview.Path)
	if err != nil {
		return preview, err
	}

	preview.Branch = strings.TrimPrefix(ref, "refs/heads/")
	if preview.Branch == "" {
		preview.Branch = "(detached HEAD)"
	}

	preview.Head, err = gitOutput(ctx, preview.Path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return preview, err
	}

	preview.Changes, err = cleanupChanges(ctx, preview.Path, skipIgnored)
	if err != nil {
		return preview, err
	}

	if tree == nil {
		preview.Blocked = "Checkout is managed outside Better Orchestrator"
		return preview, nil
	}

	preview.Base, err = cleanupBase(ctx, tree, tree.Path)
	if err != nil {
		return preview, err
	}

	commits, err := gitOutput(ctx, preview.Path, "--no-replace-objects", "log", "--format=%H %s", preview.Base+".."+preview.Head, "--")
	if err != nil {
		return preview, err
	}
	preview.Unmerged = splitGitRecords(commits, "\n")

	var reasons []string
	if ref != "refs/heads/"+tree.Branch {
		reasons = append(reasons, "The worker branch has changed")
	}

	if _, lockErr := os.Lstat(filepath.Join(tree.GitDir, "locked")); !errors.Is(lockErr, os.ErrNotExist) {
		reasons = append(reasons, "The Git worktree is locked or its lock could not be checked")
	}

	if len(preview.Changes) != 0 {
		reasons = append(reasons, "Checkout has uncommitted files")
	}

	if allowMerged && tree.BaseCommit != "" && preview.Head != tree.BaseCommit && ref == "refs/heads/"+tree.Branch {
		preview.Integrated, err = proveInOriginMain(ctx, tree.CommonDir, tree.BaseCommit, preview.Head)
		if stopped := cleanupContextError(ctx); stopped != nil {
			if err == nil {
				err = stopped
			}
			return preview, fmt.Errorf("check origin/main: %w", err)
		}
		if err != nil {
			preview.Integrated, preview.notMerged = "", "not merged into origin/main: "+err.Error()
		}
	}

	if len(preview.Unmerged) != 0 && preview.Integrated == "" {
		reasons = append(reasons, "Checkout has unmerged commits")
		if preview.notMerged != "" {
			reasons = append(reasons, preview.notMerged)
		}
	}

	preview.Blocked = strings.Join(reasons, "\n")
	if preview.Blocked == "" {
		state, err := json.Marshal(preview)
		if err != nil {
			return preview, err
		}

		fingerprint := sha256.Sum256(append([]byte(s.cleanupKey+":"+worker.LatestRequestID), state...))
		preview.Token = hex.EncodeToString(fingerprint[:])
	}

	return preview, nil
}

func cleanupChanges(ctx context.Context, path string, skipIgnored bool) ([]string, error) {
	// A worker can write a nested repository's configuration, so git status
	// must not descend into one on its own (--ignore-submodules=none would
	// run its filters). Changed submodule commits still show; uncommitted
	// changes inside submodules are found with their filters disabled, as
	// the worktree review does.
	env, err := reviewGitEnvironment(ctx, path)
	if err != nil {
		return nil, err
	}
	arguments := []string{"status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all"}
	if !skipIgnored {
		arguments = append(arguments, "--ignored=matching")
	}
	arguments = append(arguments, "--ignore-submodules=dirty")
	changes, err := reviewGit(ctx, path, env, arguments...)
	if err != nil {
		return nil, err
	}
	files := splitGitRecords(changes, "\x00")
	dirty, err := reviewDirtySubmodules(ctx, path, env, nil)
	if err != nil {
		return nil, err
	}
	for _, name := range dirty {
		files = append(files, " M "+name)
	}
	index, err := gitOutput(ctx, path, "ls-files", "-v", "-z")
	if err != nil {
		return nil, err
	}

	for _, entry := range splitGitRecords(index, "\x00") {
		if entry[0] == 'S' || entry[0] >= 'a' && entry[0] <= 'z' {
			files = append(files, "Unchecked "+entry[2:])
		}
	}

	return files, nil
}

func verifyCleanupWorktree(ctx context.Context, tree *Worktree, workerID string) error {
	if err := verifyWorktree(ctx, tree, workerID); err != nil {
		return fmt.Errorf("%w. Save local work outside the checkout and verify its owner and Git registration before cleanup", err)
	}
	return nil
}

func verifyWorktree(ctx context.Context, tree *Worktree, workerID string) error {
	path, err := filepath.EvalSymlinks(tree.Path)
	if err != nil {
		return err
	}

	registration, err := os.Lstat(filepath.Join(path, ".git"))
	if err != nil {
		return err
	}

	if path != tree.Path || !registration.Mode().IsRegular() {
		return missingProof("checkout no longer matches the recorded linked worktree")
	}

	gitDir, err := gitOutput(ctx, path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}

	commonDir, err := gitOutput(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}

	commonDir, err = filepath.EvalSymlinks(commonDir)
	if err != nil {
		return err
	}

	if gitDir != tree.GitDir || commonDir != tree.CommonDir ||
		filepath.Dir(gitDir) != filepath.Join(commonDir, "worktrees") {
		return missingProof("checkout no longer matches the recorded Git registration")
	}

	backlink, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return fmt.Errorf("read Git worktree registration path: %w", err)
	}
	registeredPath := strings.TrimSuffix(string(backlink), "\n")
	if !filepath.IsAbs(registeredPath) {
		registeredPath = filepath.Join(gitDir, registeredPath)
	}
	registeredPath, err = filepath.EvalSymlinks(registeredPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("resolve Git worktree registration path: %w", err)
	}
	if err != nil || registeredPath != filepath.Join(path, ".git") {
		return missingProof("checkout no longer matches the Git worktree registration path")
	}

	owner, err := os.ReadFile(filepath.Join(gitDir, worktreeOwnerFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read orchestrator ownership record: %w", err)
	}
	if err != nil || string(owner) != workerID {
		return missingProof("Checkout no longer has its orchestrator ownership record")
	}

	worktreePath, err := gitOutput(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}

	if worktreePath != tree.Path {
		return missingProof("checkout no longer matches the recorded Git worktree root")
	}

	return nil
}

func cleanupBase(ctx context.Context, tree *Worktree, path string) (string, error) {
	if !strings.HasPrefix(tree.BaseRef, "refs/") {
		return tree.BaseCommit, nil
	}

	_, err := gitOutput(ctx, path, "show-ref", "--verify", "--quiet", "--", tree.BaseRef)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return tree.BaseCommit, nil
		}
		return "", err
	}

	// Match the full ref so a ref ending in the same name cannot replace the original base.
	return gitOutput(ctx, path, "rev-parse", "--verify", tree.BaseRef+"^{commit}")
}

func splitGitRecords(output, separator string) []string {
	if output == "" {
		return nil
	}

	return strings.Split(strings.TrimSuffix(output, separator), separator)
}
