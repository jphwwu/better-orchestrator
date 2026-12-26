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
// proves that the worker has no undelivered results.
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
		if err := s.retryRuntimeSettlement(ctx, id); err != nil && !errors.Is(err, errWorkerWorks) {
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
		if run.active != nil || run.leftovers != nil || run.unconfirmed || len(run.worker.RequestIDs) == 0 {
			return false
		}
		for _, requestID := range run.worker.RequestIDs {
			request := s.requests[requestID]
			if request == nil || !request.request.finished() || !request.request.delivered {
				return false
			}
		}
		return true
	}
	if start, ok := s.failedStarts[id]; ok && !start.StartupPending && (start.Role != writing || start.WorktreeRemoved) {
		request := s.requests[start.LatestRequestID]
		return request != nil && request.request.finished() && request.request.delivered
	}
	return false
}
