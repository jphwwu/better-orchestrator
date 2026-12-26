package core

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
)

const runtimeCleanupInterval = 5 * time.Second

// startRuntimeCleanup collects only private runtime directories. The durable
// attempt record proves the processes ended. The request history separately
// proves that no result still waits for a coordinating conversation.
func (s *Service) startRuntimeCleanup() {
	s.active.Add(1)
	go func() {
		defer s.active.Done()
		tick := time.NewTicker(runtimeCleanupInterval)
		defer tick.Stop()
		reported := make(map[string]string)
		for s.context.Err() == nil {
			s.collectRuntimeDirectories(s.context, reported)
			select {
			case <-s.context.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func (s *Service) collectRuntimeDirectories(ctx context.Context, reported map[string]string) {
	if s.stateDir == "" {
		return
	}
	root := runtimeowner.Directory(s.stateDir, "")
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.Printf("list private runtime directories: %v", err)
		return
	}
	for _, entry := range entries {
		id := entry.Name()
		if ctx.Err() != nil {
			return
		}
		if err := s.retryRuntimeSettlement(s.context, id); err != nil && !errors.Is(err, errWorkerWorks) {
			if message := err.Error(); reported[id] != message {
				log.Printf("worker %s: %v", id, err)
				reported[id] = message
			}
			continue
		}
		unused := func() bool { return s.runtimeDataUnused(id) }
		if !unused() {
			continue
		}
		err := runtimeowner.Collect(ctx, filepath.Join(root, id), unused)
		if err == nil {
			delete(reported, id)
		} else if message := err.Error(); reported[id] != message {
			log.Printf("worker %s: %v", id, err)
			reported[id] = message
		}
	}
}

func (s *Service) retryRuntimeSettlement(ctx context.Context, id string) error {
	if ctx.Err() != nil {
		// At shutdown collect attempts already proven ended. Leave unresolved
		// process evidence for recovery.
		return nil
	}
	s.mu.Lock()
	run, err := s.workerLocked(id)
	retry := err == nil && !s.setAside[id] && run.active == nil &&
		(run.leftovers != nil || run.worker.Closed && run.hasStopped() && run.holder != nil)
	s.mu.Unlock()
	if !retry {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	return s.settleWorktree(ctx, run, nil)
}

func (s *Service) runtimeDataUnused(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setAside[id] {
		return false
	}
	if run, err := s.workerLocked(id); err == nil {
		if run.active != nil || run.leftovers != nil || run.unconfirmed {
			return false
		}
		return s.runtimeRequestsFinished(run.worker, run.worker.Closed && run.hasStopped())
	}
	if start, ok := s.failedStarts[id]; ok && !start.StartupPending &&
		(start.Role != writing || start.WorktreeRemoved ||
			start.worktreeReturned && start.AdoptedFrom != "" && start.Worktree == nil) {
		return s.runtimeRequestsFinished(start, true)
	}
	return false
}

// A retired shared worker with no owner has no conversation that can
// acknowledge it. Its persisted result is still available in history.
func (s *Service) runtimeRequestsFinished(w Worker, retired bool) bool {
	requireAck := s.privateSession || w.OwnerID != "" || !retired
	for _, id := range w.RequestIDs {
		request := s.requests[id]
		if request == nil || request.request.WorkerID != w.ID || !request.request.finished() ||
			(!request.request.delivered && (requireAck || request.unrecordedEnd)) {
			return false
		}
	}
	return len(w.RequestIDs) != 0
}
