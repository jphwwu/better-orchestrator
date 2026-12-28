package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// StartFinishedWorkerMonitor watches the service's workers until shutdown.
// delay reads the current preference. Zero disables automatic closure.
func (s *Service) StartFinishedWorkerMonitor(delay func() time.Duration) {
	monitor := finishedWorkerMonitor{service: s, now: time.Now, delay: delay, timeout: cleanupTimeout}
	s.active.Add(1)
	go func() {
		defer s.active.Done()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()

		for s.context.Err() == nil {
			monitor.scan()
			select {
			case <-ticker.C:
			case <-s.context.Done():
				return
			}
		}
	}()
}

type finishedWorkerMonitor struct {
	service *Service
	now     func() time.Time
	delay   func() time.Duration
	timeout time.Duration
}

func (m finishedWorkerMonitor) scan() {
	s := m.service
	s.mu.Lock()
	runs := slices.Clone(s.workers)
	s.mu.Unlock()

	for _, run := range runs {
		if s.context.Err() != nil {
			return
		}
		m.check(run)
	}
}

// check inspects the worker's checkout without the service lock, so a slow
// repository cannot stall requests. record then checks the worker again under
// the lock before it counts the time or closes it.
func (m finishedWorkerMonitor) check(run *workerRun) {
	s := m.service
	s.mu.Lock()
	w := run.worker
	eligible := s.canFinishLocked(run)
	s.mu.Unlock()

	if w.Closed || w.StartupPending {
		return
	}

	var reason string
	var missing bool
	switch {
	case w.Role == writing && w.Worktree != nil:
		ctx, cancel := context.WithTimeout(s.context, m.timeout)
		reason, missing = inspectFinishedWorktree(ctx, w, eligible)
		if ctx.Err() != nil {
			reason = ""
		}
		cancel()
	case eligible && w.Role == readOnly:
		reason = "reply delivered or read"
	}

	var delay time.Duration
	if reason != "" {
		delay = m.delay()
	}
	m.record(run, w, reason, missing, delay)
}

func (m finishedWorkerMonitor) record(run *workerRun, w Worker, reason string, missing bool, delay time.Duration) {
	s := m.service
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.context.Err() != nil || run.worker.Closed || run.worker.LatestRequestID != w.LatestRequestID || run.worker.Worktree != w.Worktree {
		return
	}

	finishable := s.canFinishLocked(run)
	// A writer of a run kept open does not start its wait, so one that leaves
	// the run waits a whole delay.
	if !finishable || run.worker.WorktreeRemoved != w.WorktreeRemoved || s.runKeptOpenLocked(run.worker) {
		reason = ""
	}

	latest := &s.requests[w.LatestRequestID].request
	now := m.now()
	since := latest.finishedSince
	switch {
	case reason == "":
		since = time.Time{}
	case since.IsZero() || since.Before(latest.FinishedAt):
		since = now
		if latest.FinishedAt.After(now) {
			since = latest.FinishedAt
		}
	}

	// The mark is permanent and stops the worker from taking requests, so a
	// checkout that is only moved aside for a while must not earn it. A worker
	// that is busy or whose latest request failed or was interrupted waits for
	// the user; a finished one is marked once its checkout has stayed missing
	// for missingWorktreeGrace and is still missing now.
	if !missing || !finishable {
		run.missingSince = time.Time{}
	} else if run.missingSince.IsZero() {
		run.missingSince = now
	}
	removed := missing && finishable && !run.worker.WorktreeRemoved &&
		now.Sub(run.missingSince) >= missingWorktreeGrace && checkoutMissing(w.Worktree.Path)
	if since != latest.finishedSince || removed {
		if err := s.saveFinishedState(run, since, removed); err != nil {
			log.Printf("record finished state for %s: %v", w.ID, err)
			return
		}
	}

	if reason != "" && delay > 0 && now.Sub(since) >= delay {
		reason = fmt.Sprintf("Closed automatically: %s, idle for %s", reason, idleTime(delay))
		if _, err := s.closeWorkerLocked(run, closer{actor: ServiceActor, reason: reason}); err != nil {
			log.Printf("close finished worker %s: %v", w.ID, err)
		}
	}
}

// missingWorktreeGrace is how long a finished worker's checkout must stay
// missing before the service marks the worktree as removed.
const missingWorktreeGrace = time.Hour

func checkoutMissing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

// idleTime names the delay as the preferences offer it: 1 hour, 24 hours, 7 days.
func idleTime(delay time.Duration) string {
	hours := int(delay.Hours())
	switch {
	case hours == 1:
		return "1 hour"
	case hours > 24 && hours%24 == 0:
		return fmt.Sprintf("%d days", hours/24)
	default:
		return fmt.Sprintf("%d hours", hours)
	}
}

func (s *Service) canFinishLocked(run *workerRun) bool {
	latest := s.requests[run.worker.LatestRequestID]
	// A failed or interrupted request waits for the user to decide what follows.
	stopped := latest != nil && (latest.request.Status == failed || latest.request.Status == interrupted)
	if run.worker.Closed || latest == nil || !latest.request.finished() || stopped || s.busyReasonLocked(run) != "" {
		return false
	}
	return run.worker.Role == writing || latest.request.delivered || latest.request.ResultRead
}

func inspectFinishedWorktree(ctx context.Context, w Worker, eligible bool) (reason string, missing bool) {
	tree := w.Worktree
	_, err := os.Lstat(tree.Path)
	missing = errors.Is(err, os.ErrNotExist)
	if !eligible || tree.CommonDir == "" || (err != nil && !missing) {
		return "", missing
	}

	path := tree.CommonDir
	if !missing {
		if err := verifyWorktree(ctx, tree, w.ID); err != nil {
			return "", false
		}
		ref, err := symbolicHead(ctx, tree.Path)
		if err != nil || ref != "refs/heads/"+tree.Branch {
			return "", false
		}
		files, err := cleanupChanges(ctx, tree.Path, false)
		if err != nil || slices.ContainsFunc(files, uncommitted) {
			return "", false
		}
	}

	// Removal can leave the worker branch behind. Protect its commits even
	// when there is no longer a checkout in which to inspect them.
	ref := "refs/heads/" + tree.Branch
	head, err := gitOutput(ctx, path, "--git-dir=.", "--no-replace-objects", "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		if missing {
			// --exists distinguishes an absent ref from a broken repository.
			_, err := gitOutput(ctx, path, "--git-dir=.", "show-ref", "--exists", ref)
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 2 {
				return "worktree removed", true
			}
		}
		return "", missing
	}
	base, err := cleanupBase(ctx, tree, path)
	if err != nil || !branchMerged(ctx, path, base, head) {
		return "", missing
	}

	if missing {
		return "worktree removed", true
	}
	if err := checkRemovalContent(ctx, tree, head); err != nil {
		return "", false
	}
	return "branch merged", false
}

// uncommitted reports whether a cleanup change is work the branch lacks.
// Ignored files, such as build output, do not keep a worker open: closing
// leaves the worktree on disk, and F6 cleanup still lists them.
func uncommitted(change string) bool {
	return !strings.HasPrefix(change, "!! ")
}

func branchMerged(ctx context.Context, path, base, head string) bool {
	mergeBase, err := gitOutput(ctx, path, "--no-replace-objects", "merge-base", "--all", head, base)
	if err != nil || mergeBase == "" || strings.Contains(mergeBase, "\n") {
		return false
	}
	if mergeBase == head {
		return true
	}

	// A writer that reverted its own work would leave any target unchanged.
	// Only try to detect a squash if the writer changed the shared tree.
	sharedTree, err := gitOutput(ctx, path, "--no-replace-objects", "rev-parse", "--verify", mergeBase+"^{tree}")
	if err != nil {
		return false
	}
	headTree, err := gitOutput(ctx, path, "--no-replace-objects", "rev-parse", "--verify", head+"^{tree}")
	if err != nil || headTree == sharedTree {
		return false
	}

	// A squash has different ancestry. Compare the simulated merge tree
	// with the base tree, preserving unrelated changes made since the merge.
	// Never invoke external merge drivers during a background inspection.
	args := []string{"--no-replace-objects", "-c", "merge.renormalize=false"}
	keys, err := gitOutput(ctx, path, "config", "--null", "--name-only", "--get-regexp", "^merge\\..*\\.driver$")
	if err != nil && !exitedWith(err, 1) {
		return false
	}
	for _, key := range splitGitRecords(keys, "\x00") {
		args = append(args, "-c", key+"=false")
	}
	baseTree, err := gitOutput(ctx, path, "--no-replace-objects", "rev-parse", "--verify", base+"^{tree}")
	if err != nil {
		return false
	}
	result, err := gitOutput(ctx, path, append(args, "merge-tree", "--write-tree", base, head)...)
	return err == nil && strings.TrimSpace(result) == baseTree
}
