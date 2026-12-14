package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

const historyStagePrefix = ".history-stage-"
const pendingHistory = ".history-pending"
const historyBackup = "history-v1-backup"

var historyBackupName = regexp.MustCompile("^" + historyBackup + "(-[0-9]+)?$")

// Run only on startup under service.lock. Until the rename to
// .history-pending a stage contains no committed changes.
func (s *requestState) discardHistoryStages() error {
	entries, err := os.ReadDir(s.stateDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), historyStagePrefix) {
			if err := os.RemoveAll(filepath.Join(s.stateDir, entry.Name())); err != nil {
				log.Printf("Remove abandoned history stage: %v", err)
			}
		}
	}
	return nil
}

func (s *requestState) historyWritten() {
	if s.afterHistoryWrite != nil {
		s.afterHistoryWrite()
	}
}

// Service.mu serializes transitions. A rename commits the entire batch,
// including a migration's backup. A failure before that rename publishes
// nothing. Afterwards the pending files are authoritative, even if moving
// them to their final names must wait for the next start.
func (s *requestState) commitHistory(records map[string]any, backup *migrationBackup) error {
	stage, err := os.MkdirTemp(s.stateDir, historyStagePrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	s.historyWritten()
	if backup != nil {
		dir := filepath.Join(stage, backup.name)
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
		s.historyWritten()
		for _, file := range backup.files {
			data, err := file.bytes()
			// Recovery reports unreadable files. A file we cannot copy
			// stays in place and must never be replaced.
			if errors.Is(err, os.ErrPermission) && records[file.name] == nil {
				continue
			}
			if err != nil {
				return err
			}
			if err := s.writeHistoryFile(dir, file.name, data, false); err != nil {
				return err
			}
		}
		if err := syncHistoryDir(dir); err != nil {
			return err
		}
	}
	for i, name := range slices.Sorted(maps.Keys(records)) {
		if !filepath.IsLocal(name) || filepath.Base(name) != name {
			return fmt.Errorf("invalid history filename %q", name)
		}
		dest := filepath.Join(s.stateDir, name)
		if info, err := os.Lstat(dest); err == nil {
			if !info.Mode().IsRegular() || (backup != nil && isWorkerFile(name)) {
				return fmt.Errorf("refusing to replace %s", dest)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		data, err := json.Marshal(records[name])
		if err != nil {
			return err
		}
		fullSync := backup == nil || i == len(records)-1
		if err := s.writeHistoryFile(stage, name, append(data, '\n'), fullSync); err != nil {
			return err
		}
	}
	if err := syncHistoryDir(stage); err != nil {
		return err
	}
	if err := os.Rename(stage, filepath.Join(s.stateDir, pendingHistory)); err != nil {
		return err
	}
	s.historyWritten()
	s.pendingWrites = true
	if err := s.finishHistoryWrite(); err != nil {
		if backup != nil {
			return err
		}
		// Do not tell the caller to roll back a committed transition.
		log.Printf("Committed history remains pending: %v", err)
	}
	return nil
}

func (s *requestState) writeHistoryFile(dir, name string, data []byte, fullSync bool) error {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	s.historyWritten()
	if _, err = f.Write(data); err != nil {
		return err
	}
	s.historyWritten()
	if err := syncHistoryFile(f, fullSync); err != nil {
		return err
	}
	return f.Close()
}

// On macOS File.Sync also flushes the drive cache (F_FULLFSYNC).
// During migration fsync every file, then flush the drive with the
// last replacement on the same filesystem before publishing the stage.
func syncHistoryFile(f *os.File, fullSync bool) error {
	if runtime.GOOS != "darwin" || fullSync {
		return f.Sync()
	}
	for {
		err := unix.Fsync(int(f.Fd()))
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func syncHistoryDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func pendingFiles(dir string) ([]os.DirEntry, error) {
	path := filepath.Join(dir, pendingHistory)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", path)
	}
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

// The backup sorts before request and worker files. Sync it in its final
// location before replacing even the first original.
func (s *requestState) finishHistoryWrite() error {
	entries, err := pendingFiles(s.stateDir)
	if err != nil || entries == nil {
		return err
	}
	if err := syncHistoryDir(s.stateDir); err != nil {
		return err
	}
	dir := filepath.Join(s.stateDir, pendingHistory)
	for _, entry := range entries {
		name := entry.Name()
		dest := filepath.Join(s.stateDir, name)
		isBackup := entry.IsDir() && historyBackupName.MatchString(name)
		if isBackup {
			if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("refusing to overwrite backup %s", dest)
			}
		} else if !entry.Type().IsRegular() || (!isRequestFile(name) && !isWorkerFile(name)) {
			return fmt.Errorf("unexpected pending history file %s", name)
		}
		if err := os.Rename(filepath.Join(dir, name), dest); err != nil {
			return err
		}
		s.historyWritten()
		if isBackup {
			if err := syncHistoryDir(s.stateDir); err != nil {
				return err
			}
			log.Printf("Backed up history before migration to %s", dest)
		}
	}
	if err := syncHistoryDir(s.stateDir); err != nil {
		return err
	}
	if err := os.Remove(dir); err != nil {
		return err
	}
	s.historyWritten()
	s.pendingWrites = false
	return nil
}

type historyFile struct {
	dir, name string
	pending   bool
	regular   bool
}

// Archive and check-history read a committed batch without finishing it.
// List pending names first: a file that has since moved is in the root.
func historyFiles(dir string) ([]historyFile, error) {
	pending, err := pendingFiles(dir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := map[string]historyFile{}
	for _, group := range []struct {
		entries []os.DirEntry
		pending bool
	}{{entries, false}, {pending, true}} {
		for _, entry := range group.entries {
			name := entry.Name()
			if isRequestFile(name) || isWorkerFile(name) {
				files[name] = historyFile{dir, name, group.pending, entry.Type().IsRegular()}
			}
		}
	}
	out := make([]historyFile, 0, len(files))
	for _, name := range slices.Sorted(maps.Keys(files)) {
		out = append(out, files[name])
	}
	return out, nil
}

func (f historyFile) bytes() ([]byte, error) {
	if !f.regular {
		return nil, errors.New("not a regular history file")
	}
	if f.pending {
		data, err := os.ReadFile(filepath.Join(f.dir, pendingHistory, f.name))
		if !errors.Is(err, os.ErrNotExist) {
			return data, err
		}
	}
	return os.ReadFile(filepath.Join(f.dir, f.name))
}

func (f historyFile) read(record any) ([]byte, error) {
	data, err := f.bytes()
	if err != nil {
		return nil, err
	}
	return data, json.Unmarshal(data, record)
}
