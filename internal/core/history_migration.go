package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Run after read-only recovery, so we know which combined records belong
// to set-aside workers. Those stay in place after a successful migration.
// Newly written combined records beside an existing backup are unsafe:
// an older build may have started on the migrated directory.
func (s *Service) planMigration() error {
	if len(s.legacyWorkers) == 0 {
		return nil
	}
	backup := filepath.Join(s.stateDir, historyBackup)
	info, err := os.Lstat(backup)
	if errors.Is(err, os.ErrNotExist) {
		s.migrationBackup = backup
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid history backup path %s", backup)
	}
	for id := range s.legacyWorkers {
		if !s.setAside[id] {
			return fmt.Errorf("found combined records alongside %s; refusing to overwrite the backup", backup)
		}
	}
	return nil
}

// The service holds the same directory lock as the old build. Resolve the
// combined records before recovery can change a request or any checkout.
// A separate read-only recovery identifies everything to leave untouched,
// including broken review links and worktree removal records.
func (s *Service) migrateHistory() (map[string]error, error) {
	if len(s.legacyWorkers) == 0 || s.historyCheck {
		return nil, nil
	}
	check := newService(s.context, s.stateDir, "", "")
	check.historyCheck = true
	if err := check.restore(); err != nil {
		return nil, err
	}
	excluded := map[string]error{}
	for _, problem := range check.historyProblems {
		if problem.WorkerID != "" {
			excluded[problem.WorkerID] = errors.New(problem.Reason)
		}
	}
	if check.migrationBackup == "" {
		return excluded, nil
	}
	files, err := historyFiles(s.stateDir)
	if err != nil {
		return nil, err
	}
	originals := make([]historyFile, 0, len(files))
	for _, file := range files {
		if file.regular {
			originals = append(originals, file)
		}
	}
	records := make(map[string]any)
	for _, run := range s.requests {
		r := run.request
		if !s.legacyWorkers[r.WorkerID] || check.setAside[r.WorkerID] {
			continue
		}
		w := s.requestWorkerLocked(r)
		records[workerFilename(w.ID)] = recordWorker(w)
		records[r.RequestID+".json"] = recordRequest(r)
	}
	return excluded, s.commitHistory(records, originals)
}
