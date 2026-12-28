package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sync"

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// errWorkerWorks answers settleWorktree for a worker whose request runs: what
// changes the worktree then is the request.
var errWorkerWorks = errors.New("the worker is working")

// settleWorktree makes sure that nothing of the worker's earlier requests can
// still change its worktree. It is the one place every use of the worktree goes
// through: a request, a WIP commit after the session ended, a review, a
// removal and a handover. These things can still change it:
//
//   - a process the runtime could not end after a request,
//   - what a session left whose process ended since, for whatever reason,
//   - runtime processes that outlived the service that started them,
//   - an interrupted Git broker step.
//
// settleWorktree tries again to end them, and while it fails, the caller leaves
// the worktree alone. One caller at a time looks, and none while a request of
// another caller runs, so that nobody ends that request's processes. request is
// the caller's own. The caller does not hold the service's lock.
func (s *Service) settleWorktree(ctx context.Context, run *workerRun, request *requestRun) error {
	run.settling.Lock()
	defer run.settling.Unlock()
	s.mu.Lock()
	working := run.active != nil && run.active != request
	holder, unconfirmed, leftovers := run.holder, run.unconfirmed, run.leftovers
	leftoversGeneration := run.leftoversGeneration
	w := run.worker
	s.mu.Unlock()
	if working {
		return errWorkerWorks
	}

	if leftovers != nil {
		if err := leftovers(ctx); err != nil {
			return heldWorktreeError(err)
		}
	}
	ended := holder != nil && !holder.Reusable()
	_, ending := holder.(*endingHolder)
	if ended && !ending {
		// A queued request can see a disconnected runtime before its
		// idle loop closes it. Close can reveal an unresolved ownership
		// check, so the final sweep must see the closed handle.
		holder.Close()
	}
	if holder != nil && (unconfirmed || ended) {
		if err := holder.EndWorkerProcesses(); err != nil {
			return heldWorktreeError(err)
		}
	}
	if err := settleWorktreeGit(ctx, w); err != nil {
		return heldWorktreeError(err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if run.leftoversGeneration != leftoversGeneration {
		return heldWorktreeError(errors.New("another runtime attempt needs to be settled"))
	}
	run.leftovers = nil
	if run.holder == holder {
		run.unconfirmed = false
		// An ender-only session holds the worktree only while its previous
		// process sweep is unconfirmed, even if the session can be reused.
		if ended || ending {
			run.holder = nil
		}
	}
	return nil
}

func settleWorktreeGit(ctx context.Context, w Worker) error {
	tree := w.Worktree
	if w.Role != writing || tree == nil || w.WorktreeRemoved || w.WorktreeHandedTo != "" {
		return nil
	}
	return sandbox.SettleGitBroker(ctx, tree.Path, sandbox.GitMetadata{
		CommonDir: tree.CommonDir, GitDir: tree.GitDir, Branch: tree.Branch,
	})
}

// endForHandover ends the session of a worker whose worktree another one gets,
// and confirms the end. A cancel that came before the prompt or after the last
// answer leaves the session open. If the other worker does not start, the next
// request restores it.
func (s *Service) endForHandover(run *workerRun) error {
	s.mu.Lock()
	holder := run.holder
	s.mu.Unlock()
	if holder != nil {
		holder.Close()
	}
	return s.settleWorktree(s.context, run, nil)
}

func heldWorktreeError(err error) error {
	return fmt.Errorf("something of the worker's earlier request may still change its worktree: %w", err)
}

// refuseHeldWorktree ends the request with the reason when the worker's
// worktree cannot be used, and reports whether it did.
func (s *Service) refuseHeldWorktree(run *workerRun, request *requestRun) bool {
	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()
	err := s.settleWorktree(ctx, run, request)
	if err == nil {
		return false
	}
	s.blockWIP(request, heldWorktreeReason)
	s.saveCanceledWIP(run, request)
	s.complete(run, request, "", err)
	return true
}

const heldWorktreeReason = "something of the worker's earlier request may still change the worktree"

// holdWorktree is hold for a caller without the service's lock.
func (s *Service) holdWorktree(run *workerRun, session worker.Session, unconfirmed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run.hold(session, unconfirmed)
}

// hold makes the session the one settleWorktree asks, from now until its end is
// confirmed. unconfirmed says that it could not end what it started. The
// service's lock guards the run.
func (run *workerRun) hold(session worker.Session, unconfirmed bool) {
	if source, ok := session.(worker.MCPServerStatusSource); ok {
		run.mcpStatusSource = source
	}
	if holder, ok := session.(worker.WorktreeHolder); ok {
		run.holder, run.unconfirmed = holder, unconfirmed
		return
	}
	ender, ok := session.(worker.ProcessEnder)
	if !ok {
		return
	}
	// A session without HoldsWorktree holds the worktree only from an
	// unconfirmed end on. The wrapper keeps the session, closed or not, so that
	// the end is tried again. An ender-only session that ended cleanly does not clear an old hold.
	// A new session can start only after settlement confirmed the old one.
	if unconfirmed {
		run.holder, run.unconfirmed = &endingHolder{Session: session, ProcessEnder: ender}, true
	}
}

// endingHolder holds the worktree for a session that can end its worker's
// processes but does not hold the worktree on its own.
type endingHolder struct {
	worker.Session
	worker.ProcessEnder
}

func (*endingHolder) HoldsWorktree() {}

// watchLeftovers notes, for every restored worker, how to end what a crash of
// an earlier service left. It runs before anything else uses the service, so
// it captures the adapter and the worker's home before the service starts.
func (s *Service) watchLeftovers() {
	for _, run := range s.workers {
		run.leftovers = s.leftoversOf(run.worker)
	}
	for _, start := range append(slices.Collect(maps.Values(s.failedStarts)), s.skippedStarts...) {
		if start.AdoptedFrom != "" {
			s.holdForStart(start.AdoptedFrom, start)
		}
	}
}

// holdForStart makes the worker that gets its worktree back from a failed start
// wait for what that start left too.
func (s *Service) holdForStart(workerID string, start Worker) {
	left := s.leftoversOf(start)
	if left == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	run, err := s.workerLocked(workerID)
	if err != nil {
		return
	}
	run.addLeftoversLocked(left)
}

// addLeftoversLocked makes settleWorktree end what left too, after what it
// ends already. The service's lock guards the run.
func (run *workerRun) addLeftoversLocked(left func(context.Context) error) {
	run.leftoversGeneration++
	own := run.leftovers
	run.leftovers = func(ctx context.Context) error {
		if own != nil {
			if err := own(ctx); err != nil {
				return err
			}
		}
		return left(ctx)
	}
}

// settleFailedOpen settles what a failed open of a runtime left, before the
// request reads the worktree: a record of the attempt that could not show that
// nothing of it runs. An open that ended everything leaves no record and
// holds nothing. While the attempt is unsettled the worktree stays held for the
// later requests too.
func (s *Service) settleFailedOpen(run *workerRun, request *requestRun) error {
	s.mu.Lock()
	w := run.worker
	s.mu.Unlock()
	left := s.ownerLeftovers(w)
	if left == nil {
		return nil
	}
	s.mu.Lock()
	run.addLeftoversLocked(left)
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
	defer cancel()
	return s.settleWorktree(ctx, run, request)
}

// endLeftoversOf ends what a start that failed left, whose worktree goes.
func (s *Service) endLeftoversOf(w Worker) error {
	left := s.leftoversOf(w)
	if w.Role != writing {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.context), cleanupTimeout)
	defer cancel()
	if left != nil {
		if err := left(ctx); err != nil {
			return heldWorktreeError(err)
		}
	}
	if err := settleWorktreeGit(ctx, w); err != nil {
		return heldWorktreeError(err)
	}
	return nil
}

// leftoversOf returns how to end what the processes of a writer's earlier
// runtime attempts left, or nil when there is nothing to look at. Two things
// are looked at, the runtime's own check first (Copilot CLI's note in its
// home) and then the attempt records every writing runtime saved before it
// started (ownerLeftovers).
func (s *Service) leftoversOf(w Worker) func(context.Context) error {
	runtime := w.Runtime.orDefault()
	backend := s.backends.Registered(worker.Runtime(runtime))
	if backend == nil {
		return func(context.Context) error {
			return fmt.Errorf("this service has no %s runtime to check what still runs", runtime.Label())
		}
	}
	var runtimeEnds func(context.Context) error
	if ender, ok := backend.(worker.LeftoverEnder); ok {
		descriptor := worker.Descriptor{Runtime: worker.Runtime(runtime), Role: worker.Role(w.Role)}
		if home, ok := backend.(worker.SessionHome); ok {
			descriptor.RuntimeHome = home.SessionHome(s.stateDir, w.ID)
		}
		runtimeEnds = func(ctx context.Context) error { return ender.EndLeftoverProcesses(ctx, descriptor) }
	}
	owned := s.ownerLeftovers(w)
	switch {
	case owned == nil:
		return runtimeEnds
	case runtimeEnds == nil:
		return owned
	}
	return func(ctx context.Context) error {
		if err := runtimeEnds(ctx); err != nil {
			return err
		}
		return owned(ctx)
	}
}

// ownerLeftovers settles the attempt records of the worker's runtimes
// (runtimeowner), or returns nil when it has none. The records are those that
// exist now: a record that a later attempt of the worker makes is not settled
// by what this returns. When the records cannot be listed, the first listing
// that works is the snapshot, and until then the worktree stays held: an
// unreadable directory is not an empty one.
func (s *Service) ownerLeftovers(w Worker) func(context.Context) error {
	records := runtimeowner.Directory(s.stateDir, w.ID)
	ids, listErr := runtimeowner.Pending(records)
	known := listErr == nil || errors.Is(listErr, runtimeowner.ErrForeignFiles)
	if known && len(ids) == 0 && listErr == nil {
		return nil
	}
	var mu sync.Mutex
	return func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		now, listErr := runtimeowner.Pending(records)
		foreign := errors.Is(listErr, runtimeowner.ErrForeignFiles)
		if listErr != nil && !foreign {
			return listErr
		}
		if !known {
			ids, known = now, true
		}
		// Files of another build stay a reason to hold until they are gone.
		return errors.Join(listErr, runtimeowner.Settle(ctx, records, ids))
	}
}

// endLeftoversInBackground ends early what a crash of the service left, also
// for a worker that gets no further request. What fails is tried again when
// the worker's worktree is used.
func (s *Service) endLeftoversInBackground() {
	left := make(map[string]*workerRun)
	for _, run := range s.workers {
		if s.setAside[run.worker.ID] {
			continue
		}
		if run.leftovers != nil || run.worker.Role == writing && run.worker.Worktree != nil {
			left[run.worker.ID] = run
		}
	}
	var failed []Worker
	for _, start := range s.failedStarts {
		if !s.setAside[start.ID] && start.Role != writing {
			failed = append(failed, start)
		}
	}
	if len(left) == 0 && len(failed) == 0 {
		return
	}
	s.active.Add(1)
	go func() {
		defer s.active.Done()
		for id, run := range left {
			if s.context.Err() != nil {
				return
			}
			if err := s.settleWorktree(s.context, run, nil); err != nil && !errors.Is(err, errWorkerWorks) {
				log.Printf("worker %s: %v", id, err)
			}
		}
		for _, start := range failed {
			if s.context.Err() != nil {
				return
			}
			if left := s.leftoversOf(start); left != nil {
				ctx, cancel := context.WithTimeout(s.context, cleanupTimeout)
				err := left(ctx)
				cancel()
				if err != nil {
					log.Printf("failed start %s: %v", start.ID, err)
				}
			}
		}
	}()
}

// restoresAfterStop reports whether the next request restores the session
// although the service ended its process.
func restoresAfterStop(session worker.Session) bool {
	restorer, ok := session.(worker.StopRestorer)
	return ok && restorer.RestoresAfterStop()
}

// checkWorktreeHandover refuses to hand the worktree of w to a runtime that
// needs a closed directory around it (closesWorktreeParent) when it has none.
// Moving it is no way out: Git refuses that with submodules, and the records of
// the old worker, which keeps the worktree when the start fails, would name a
// path that is gone.
func (s *Service) checkWorktreeHandover(w Worker, next Runtime) error {
	if w.Role != writing || w.Worktree == nil || w.WorktreeRemoved || !s.closesWorktreeParent(next) || ownWorktreeParent(w.Worktree.Path) != "" {
		return nil
	}
	return fmt.Errorf("a %s writer cannot take over a worktree that %s started: it needs one in a closed directory of its own, or a command could put a link in its place. "+
		"Cancel the request and start a new %s writer with base %s", next.Label(), w.Runtime.Label(), next.Label(), w.Worktree.Branch)
}
