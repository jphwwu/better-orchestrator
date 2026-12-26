package core

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// A runtime record is the runtime's own account of a worker's conversation:
// OpenCode's sanitized session export, Claude Code's transcript. The service
// keeps one when a request is canceled, restarted or fails, so a stall can be
// analysed afterwards (see diagnose). It copies no database and no login.
// Exports live in the root state directory, also for a private session,
// whose own directory may never run again to prune them, and only their age
// and size remove them: closing a worker does not, and a restart closes the
// old one.
const (
	runtimeRecordsDirectory = "runtime-records"
	runtimeRecordMaxAge     = 7 * 24 * time.Hour
	runtimeRecordMaxBytes   = 1 << 30
)

// runtimeRecordsPath is the directory of the exports.
func (s *Service) runtimeRecordsPath() string {
	return filepath.Join(s.workerProfilesDirectory, runtimeRecordsDirectory)
}

// keepRuntimeRecord asks the request's session for its runtime's record when
// the request was canceled or failed, before the process or the private
// profile of the session goes. A record that cannot be made never holds up
// the request: the request and the service log say why there is none. With
// unconfirmed set, a process of the worker may still write where the record is
// read, so nothing is.
func (s *Service) keepRuntimeRecord(run *workerRun, request *requestRun, session worker.Session, runErr, unconfirmed error) {
	keeper, ok := session.(worker.RecordKeeper)
	if !ok || s.context.Err() != nil || s.historyCheck {
		return
	}
	if !request.isCanceled() && !requestFailed(runErr) {
		return
	}

	id := request.request.RequestID
	var record worker.RuntimeRecord
	err := unconfirmed
	if err != nil {
		err = fmt.Errorf("nothing was read while a process of the worker may still run: %w", err)
	} else {
		record, err = keeper.KeepRecord(s.context, s.runtimeRecordsPath(), id+".json")
	}
	record.At = s.currentTime().UTC()
	if err != nil {
		s.mu.Lock()
		filter := request.output.Filter
		s.mu.Unlock()
		record.Path, record.Error = "", filter.Error(err).Error()
		log.Printf("request %s (worker %s): no runtime record: %v", id, run.worker.ID, record.Error)
	} else {
		log.Printf("request %s (worker %s): kept the %s of its runtime session: %s", id, run.worker.ID, record.Kind, record.Path)
	}

	s.mu.Lock()
	request.request.RuntimeRecord = &record
	s.mu.Unlock()
	s.pruneRuntimeRecordsNow()
}

// pruneRuntimeRecords removes the exports older than maxAge and then, while
// the rest is larger than maxBytes together, the oldest first.
func pruneRuntimeRecords(directory string, now time.Time, maxAge time.Duration, maxBytes int64) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}

	type file struct {
		path     string
		size     int64
		modified time.Time
	}
	var files []file
	var total int64
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		if now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(path)
			continue
		}
		files = append(files, file{path, info.Size(), info.ModTime()})
		total += info.Size()
	}

	slices.SortFunc(files, func(a, b file) int { return a.modified.Compare(b.modified) })
	for _, oldest := range files {
		if total <= maxBytes {
			return
		}
		_ = os.Remove(oldest.path)
		total -= oldest.size
	}
}

// runtimeRecordPruneInterval is how often a running service applies the
// limits, so an export stays at most this long past its age.
const runtimeRecordPruneInterval = time.Hour

// startRuntimeRecordPruning applies the limits when a service starts and
// then every runtimeRecordPruneInterval until it stops, so a record nobody
// made room for stays no longer than its age, also while the service runs.
func (s *Service) startRuntimeRecordPruning() {
	if s.historyCheck {
		return
	}
	s.pruneRuntimeRecordsNow()
	s.afterFunc(runtimeRecordPruneInterval, func() {
		if s.context.Err() == nil {
			s.startRuntimeRecordPruning()
		}
	})
}

// pruneRuntimeRecordsNow applies the limits once.
func (s *Service) pruneRuntimeRecordsNow() {
	if s.historyCheck || strings.TrimSpace(s.workerProfilesDirectory) == "" {
		return
	}
	pruneRuntimeRecords(s.runtimeRecordsPath(), s.currentTime(), runtimeRecordMaxAge, runtimeRecordMaxBytes)
}
