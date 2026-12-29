package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Removal authorities. Only a close and the discard of a rejected start may
// delete the start branch; the reviewed archive cleanup never does.
const (
	removalByCleanup       = "cleanup"
	removalByClose         = "close"
	removalByRejectedStart = "rejected-start"
)

// newRemovalAcceptance builds the proof that is saved before Git runs. The
// branch is marked for deletion only for a close or a rejected start, never for
// a restored worktree, and only while its tip is exactly the base commit or, for
// a close, the inspected commit that origin/main holds.
func newRemovalAcceptance(ctx context.Context, review cleanupReview, tree *Worktree, inspected CleanupPreview, token string) (*removalAcceptance, error) {
	accepted := &removalAcceptance{
		Operation: rand.Text(), Authority: review.authority, Head: inspected.Head, Token: token,
		Integrated: inspected.Integrated,
	}
	if accepted.Authority == "" {
		accepted.Authority = removalByCleanup
	}
	tip, err := branchTip(ctx, review.worker.Repository, tree.Branch)
	if err != nil && review.authority == removalByClose {
		return nil, fmt.Errorf("check branch tip before worktree removal: %w", err)
	}
	accepted.BranchTip = tip
	if evidence, err := branchEvidence(tree.CommonDir, tree.Branch, accepted.BranchTip); err == nil {
		accepted.BranchEvidence = evidence
	}
	// Without evidence of the very ref that was inspected (a packed or replaced
	// ref, for one), the branch is never deleted.
	accepted.DeleteBranch = review.deleteBranch && !tree.Restored && tree.BaseCommit != "" &&
		(accepted.BranchTip == tree.BaseCommit ||
			accepted.Integrated != "" && accepted.BranchTip == inspected.Head) &&
		accepted.BranchEvidence != ""

	return accepted, nil
}

// branchTip returns the object ID of refs/heads/branch, or "" when it does not
// exist.
func branchTip(ctx context.Context, repository, branch string) (string, error) {
	if _, err := os.Stat(repository); err != nil {
		return "", err
	}
	tip, err := gitOutput(ctx, repository, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}

	return tip, err
}

// fileIdentity describes a file Git keeps for a branch: whether it exists, and
// if so its device, inode, size, modification time and content.
func fileIdentity(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "absent", nil
	}
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)

	return fmt.Sprintf("%d:%d:%d:%d:%x", stat.Dev, stat.Ino, info.Size(), info.ModTime().UnixNano(), sum), nil
}

// branchEvidence fingerprints the loose ref file and the reflog file of the
// branch as they are now. A ref that is not a loose file with the expected
// object ID (packed, replaced, unreadable) has no evidence: the error keeps the
// branch. Deleting and creating the branch again at the same commit changes the
// files' identity, and so does any later update, reflog entry or reset.
func branchEvidence(commonDir, branch, tip string) (string, error) {
	ref := filepath.Join(commonDir, "refs", "heads", filepath.FromSlash(branch))
	identity, err := fileIdentity(ref)
	if err != nil {
		return "", err
	}
	if identity == "absent" {
		return "", errors.New("the branch ref is not a loose file")
	}
	data, err := os.ReadFile(ref)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(data)) != tip {
		return "", errors.New("the branch ref does not hold the expected commit")
	}
	reflog, err := fileIdentity(filepath.Join(commonDir, "logs", "refs", "heads", filepath.FromSlash(branch)))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(identity + "|" + reflog))

	return hex.EncodeToString(sum[:]), nil
}

// removeAcceptedBranch deletes the branch an acceptance covered, and only
// while it is provably the branch that was inspected: its ref and reflog files
// match the evidence saved at acceptance, its reflog holds no other commit, no
// stash names it, and no checkout has it. The files are read from the
// repository, never from the removed worktree. The deletion itself compares
// the exact object ID in one Git step. It returns removed when the branch is
// gone, kept when it stays for good, and an error when Git could not tell,
// which a later retry may settle. A branch that is absent counts as deleted
// only when no reflog remains. It never prunes.
func removeAcceptedBranch(ctx context.Context, repository string, tree *Worktree, accepted *removalAcceptance) (removed bool, kept string, err error) {
	if !accepted.permitsBranchRemoval(tree) {
		return false, "the saved acceptance does not authorize removal of this branch", nil
	}
	commonDir, err := gitOutput(ctx, repository, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return false, "", err
	}
	commonDir, err = filepath.EvalSymlinks(commonDir)
	if err != nil || commonDir != tree.CommonDir {
		return false, "the repository no longer matches the recorded common Git directory", nil
	}
	if accepted.BranchEvidence == "" {
		return false, "no evidence of the inspected branch was saved", nil
	}
	tip, err := branchTip(ctx, repository, tree.Branch)
	if err != nil {
		return false, "", err
	}
	logPath := filepath.Join(tree.CommonDir, "logs", "refs", "heads", filepath.FromSlash(tree.Branch))
	if tip == "" {
		if _, err := os.Lstat(logPath); !errors.Is(err, os.ErrNotExist) {
			return false, "the branch is absent, but a reflog of it remains", nil
		}
		return true, "", nil
	}
	if tip != accepted.BranchTip {
		return false, fmt.Sprintf("the branch moved from %s to %s after the removal was accepted", accepted.BranchTip, tip), nil
	}
	verify := func() string {
		evidence, err := branchEvidence(tree.CommonDir, tree.Branch, tip)
		if err != nil {
			return "the branch cannot be verified: " + err.Error()
		}
		if evidence != accepted.BranchEvidence {
			return "the branch was replaced or changed after the removal was accepted"
		}
		return ""
	}
	if reason := verify(); reason != "" {
		return false, reason, nil
	}

	commits, err := gitOutput(ctx, repository, "rev-list", "-g", "refs/heads/"+tree.Branch)
	if err != nil {
		return false, "", err
	}
	for _, commit := range splitGitRecords(commits, "\n") {
		if commit == accepted.BranchTip {
			continue
		}
		holds := false
		if accepted.Integrated != "" {
			if holds, err = isAncestor(ctx, tree.CommonDir, commit, accepted.BranchTip); err != nil {
				return false, "", err
			}
		}
		if !holds {
			return false, "the branch reflog holds commits that are no longer on it", nil
		}
	}
	// Merged work is proven again, against origin/main as it is now, and the
	// deletion fails if that ref moves before Git has locked both.
	input := fmt.Sprintf("delete refs/heads/%s %s\n", tree.Branch, accepted.BranchTip)
	if accepted.Integrated != "" {
		origin, err := proveInOriginMain(ctx, tree.CommonDir, tree.BaseCommit, accepted.BranchTip)
		if err != nil {
			// A stopped probe says nothing about inclusion. Leave the step
			// pending so a later close can check it again.
			var exit *exec.ExitError
			if cleanupContextError(ctx) != nil || errors.As(err, &exit) || errors.Is(err, exec.ErrWaitDelay) {
				return false, "", fmt.Errorf("check origin/main for branch deletion: %w", err)
			}
			return false, "not merged into origin/main: " + err.Error(), nil
		}
		input += fmt.Sprintf("verify %s %s\n", originMain, origin)
	}

	stashed, err := branchStashed(ctx, repository, tree.Branch)
	if err != nil {
		return false, "", err
	}
	if stashed {
		return false, "the branch has a stash", nil
	}

	path, err := checkoutOfBranch(ctx, repository, tree.Branch, "")
	if err != nil {
		return false, "", err
	}
	if path != "" {
		return false, "the branch is checked out at " + path, nil
	}

	// The last look comes right before the compare-and-delete.
	if !worktreeWasRemoved(tree) {
		return false, "the worktree or its Git registration exists again", nil
	}
	if reason := verify(); reason != "" {
		return false, reason, nil
	}
	if err := cleanupContextError(ctx); err != nil {
		return false, "", fmt.Errorf("before branch deletion: %w", err)
	}
	command := gitCommand(ctx, tree.CommonDir, "--git-dir=.", "update-ref", "--no-deref", "--stdin")
	command.Stdin = strings.NewReader(input)
	_, err = readGitOutput(command, tree.CommonDir, []string{"update-ref", "--no-deref", "--stdin"})
	return err == nil, "", err
}

// checkoutOfBranch returns a checkout other than except that has branch
// checked out, or "".
func checkoutOfBranch(ctx context.Context, repository, branch, except string) (string, error) {
	listing, err := gitOutput(ctx, repository, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", err
	}
	var path string
	for _, line := range strings.Split(listing, "\x00") {
		if value, found := strings.CutPrefix(line, "worktree "); found {
			path = value
		}
		if line == "branch refs/heads/"+branch && path != except {
			return path, nil
		}
	}

	return "", nil
}

// mergedBranchRefusal says why the branch of merged work could not be deleted
// after its worktree, or returns "".
func mergedBranchRefusal(ctx context.Context, repository string, tree *Worktree, accepted *removalAcceptance) string {
	commonDir, err := gitOutput(ctx, repository, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "could not check the repository for branch deletion: " + err.Error()
	}
	commonDir, err = filepath.EvalSymlinks(commonDir)
	if err != nil || commonDir != tree.CommonDir {
		return "the repository no longer matches the recorded common Git directory"
	}
	if _, err := branchEvidence(tree.CommonDir, tree.Branch, accepted.Head); err != nil {
		return "the merged branch cannot be verified for deletion: " + err.Error()
	}
	if !accepted.permitsBranchRemoval(tree) {
		return "the merged branch cannot be verified for deletion"
	}
	other, err := checkoutOfBranch(ctx, repository, tree.Branch, tree.Path)
	if err != nil {
		return "could not check where the branch is checked out: " + err.Error()
	}
	if other != "" {
		return "the branch is also checked out at " + other
	}

	return ""
}

// checkMergedUnchanged is the last look before Git removes a merged worktree.
// It repeats the checks of ownership, checkout and branch identity, files,
// ignored ones included, and the proof against origin/main. Other removals
// have nothing to check here.
func (s *Service) checkMergedUnchanged(ctx context.Context, review cleanupReview, tree *Worktree, accepted *removalAcceptance) error {
	if accepted.Integrated == "" {
		return nil
	}

	s.mu.Lock()
	// The reservation of this removal would count as a blocker of its own.
	delete(s.removing, tree.Path)
	blocker := s.recheckCleanupLocked(review)
	s.removing[tree.Path] = true
	s.mu.Unlock()
	if blocker != "" {
		return errors.New(blocker)
	}
	if err := verifyCleanupWorktree(ctx, tree, review.worker.ID); err != nil {
		return err
	}
	ref, err := symbolicHead(ctx, tree.Path)
	if err != nil {
		return err
	}
	head, err := gitOutput(ctx, tree.Path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	if ref != "refs/heads/"+tree.Branch || head != accepted.Head {
		return errors.New("the checkout moved while it was checked")
	}
	files, err := cleanupChanges(ctx, tree.Path, false)
	if err != nil {
		return err
	}
	if len(files) > 0 {
		return errors.New("the checkout holds uncommitted or ignored files")
	}
	if review.beforeRemove != nil {
		if reason := review.beforeRemove(CleanupPreview{Head: head, Integrated: accepted.Integrated}); reason != "" {
			return errors.New(reason)
		}
	}
	evidence, err := branchEvidence(tree.CommonDir, tree.Branch, accepted.Head)
	if err != nil || evidence != accepted.BranchEvidence {
		return errors.Join(errors.New("the branch changed while the worktree was checked"), err)
	}
	origin, err := proveInOriginMain(ctx, tree.CommonDir, tree.BaseCommit, head)
	if err != nil {
		if cleanupContextError(ctx) != nil {
			return fmt.Errorf("final check of origin/main: %w", err)
		}
		return fmt.Errorf("not merged into origin/main: %w", err)
	}
	if origin != accepted.Integrated {
		return errors.New(originMain + " moved while the worktree was checked")
	}

	return nil
}

// finishRemovalBranch runs the branch step of an accepted removal and records
// its outcome, as long as operation still owns the record.
func (s *Service) finishRemovalBranch(ctx context.Context, worker Worker, removal worktreeRemoval) error {
	if !removal.Checked || removal.Failed {
		return errors.New("no successful final worktree check was recorded")
	}
	tree := worker.Worktree
	removed, kept, err := removeAcceptedBranch(ctx, worker.Repository, tree, removal.Accepted)
	switch {
	case err != nil:
		return fmt.Errorf("branch cleanup: %w", err)
	case kept != "":
		log.Printf("worker %s: kept its branch %s: %s", worker.ID, tree.Branch, kept)
	}
	err = s.updateWorktreeRemoval(worker, removal.Accepted.Operation, func(record *worktreeRemoval) {
		record.Removed = true
		record.BranchRemoved = removed
		record.BranchKept = kept
	})
	if err != nil {
		return fmt.Errorf("record the branch step: %w", err)
	}
	return nil
}

// resumeAcceptedRemovals runs once at service start. For every accepted
// removal whose worktree is already gone it checks again that nothing uses the
// branch and finishes the branch step the acceptance covered. It never removes
// a worktree and never widens what was accepted: a record without proof, a
// worktree that is still there and a half-removed one are kept, and the reason
// shows in the cleanup preview.
func (s *Service) resumeAcceptedRemovals() {
	if s.historyCheck {
		return
	}
	s.mu.Lock()
	runs := make([]*workerRun, 0, len(s.workers))
	for _, run := range s.workers {
		if !s.setAside[run.worker.ID] && run.worker.Worktree != nil && run.worker.Role == writing {
			runs = append(runs, run)
		}
	}
	s.mu.Unlock()

	for _, run := range runs {
		s.resumeAcceptedRemoval(run)
	}
}

func (s *Service) resumeAcceptedRemoval(run *workerRun) {
	s.mu.Lock()
	worker := run.worker
	busy := s.removing[worker.Worktree.Path]
	if !busy {
		// The same gate that guards a removal keeps a concurrent close or cleanup out.
		s.removing[worker.Worktree.Path] = true
	}
	s.mu.Unlock()
	if busy {
		return
	}
	defer func() {
		s.mu.Lock()
		delete(s.removing, worker.Worktree.Path)
		s.mu.Unlock()
	}()

	removal, err := s.loadWorktreeRemoval(worker)
	if err != nil || removal == nil {
		return
	}
	if phase, note := removalPhase(worker, removal); phase != removalBranchPending {
		if note != "" {
			log.Printf("worker %s: %s", worker.ID, note)
		}
		return
	}

	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()
	if err := s.resumePendingBranch(ctx, run, worker, *removal); err != nil {
		log.Printf("worker %s: could not confirm branch cleanup: %v", worker.ID, err)
	}
}

// Both startup and a repeated close hold the removal reservation and have
// matched a pending acceptance to this worker and its missing checkout.
func (s *Service) resumePendingBranch(ctx context.Context, run *workerRun, worker Worker, removal worktreeRemoval) error {
	if err := s.settleWorktree(ctx, run, nil); err != nil {
		return err
	}
	registered, err := worktreeRegisteredAt(ctx, worker.Repository, worker.Worktree.Path)
	if err != nil {
		return fmt.Errorf("check worktree registration: %w", err)
	}
	if registered {
		return errors.New("Git still registers the worktree")
	}
	return s.finishRemovalBranch(ctx, worker, removal)
}

type removalPhaseKind int

const (
	removalComplete removalPhaseKind = iota
	// removalBranchPending: the worktree is gone and the accepted branch step is open.
	removalBranchPending
	// removalHeld: nothing is resumed; the note says why.
	removalHeld
)

// removalPhase classifies a removal record against what is on disk, without
// changing anything. The note is "" for a finished record.
func removalPhase(worker Worker, removal *worktreeRemoval) (removalPhaseKind, string) {
	tree := worker.Worktree
	_, pathErr := os.Lstat(tree.Path)
	_, gitErr := os.Lstat(tree.GitDir)
	pathGone, gitGone := errors.Is(pathErr, os.ErrNotExist), errors.Is(gitErr, os.ErrNotExist)
	gone := pathGone && gitGone

	if removal.Failed {
		return removalHeld, "The accepted removal failed. Its branch is kept; review the cleanup again to accept another removal."
	}
	if removal.Accepted == nil {
		if gone {
			return removalComplete, ""
		}
		return removalHeld, "An earlier removal was recorded without an accepted action. It is not resumed: review the cleanup again and accept it."
	}

	switch {
	case gone:
		switch {
		case removal.BranchKept != "":
			return removalComplete, "Branch " + tree.Branch + " was kept: " + removal.BranchKept + "."
		case !removal.Checked && (!removal.Removed || removal.Accepted.DeleteBranch && !removal.BranchRemoved):
			return removalHeld, "No final check was recorded for this removal. The branch is kept. Inspect its commits and Git registration before any manual cleanup."
		case removal.Accepted.DeleteBranch && !removal.BranchRemoved:
			return removalBranchPending, "The worktree is gone; deleting branch " + tree.Branch + " is still open and is retried at the next service start."
		}
		return removalComplete, ""
	case removal.Removed:
		return removalHeld, "The removal was recorded as done, but " + tree.Path + " or its Git registration exists again. It is kept."
	case pathGone:
		return removalHeld, fmt.Sprintf("An accepted removal stopped after the checkout directory was deleted. Git still has its registration at %s. Nothing was resumed: check it with `git worktree list` and remove it by hand.", tree.GitDir)
	case gitGone:
		return removalHeld, fmt.Sprintf("An accepted removal stopped after Git dropped its registration, but %s remains and may hold files. Nothing was resumed: inspect it and remove it by hand.", tree.Path)
	}

	return removalHeld, "An accepted removal did not finish. Nothing was resumed: review the cleanup again to remove it."
}

// removalNote explains an open removal record for the cleanup preview. It reads
// the record and changes nothing.
func (s *Service) removalNote(worker Worker) string {
	removal, err := s.loadWorktreeRemoval(worker)
	if err != nil {
		return "The worktree removal record cannot be read: " + err.Error()
	}
	if removal == nil {
		return ""
	}
	_, note := removalPhase(worker, removal)

	return note
}
