package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Run after read-only recovery. A repaired worker or one added by an
// older build can need migration even after a successful first upgrade.
func (s *Service) planMigration() error {
	for id := range s.legacyWorkers {
		if !s.setAside[id] {
			var err error
			s.migrationBackup, err = nextHistoryBackup(s.stateDir)
			return err
		}
	}
	return nil
}

func nextHistoryBackup(dir string) (string, error) {
	first := filepath.Join(dir, historyBackup)
	path := first
	for n := 2; ; n++ {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("invalid history backup path %s", path)
		}
		path = fmt.Sprintf("%s-%d", first, n)
	}
}

type migrationBackup struct {
	name  string
	files []historyFile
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
	backup := &migrationBackup{name: filepath.Base(check.migrationBackup)}
	for _, file := range files {
		// The first backup captures the original state. Later ones need
		// only the combined records we are about to replace.
		if file.regular && (backup.name == historyBackup || records[file.name] != nil) {
			backup.files = append(backup.files, file)
		}
	}
	if err := s.commitHistory(records, backup); err != nil {
		return nil, err
	}
	for id := range s.legacyWorkers {
		if !check.setAside[id] {
			delete(s.legacyWorkers, id)
		}
	}
	return excluded, nil
}
