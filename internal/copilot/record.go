package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// sessionStateDirectory is where Copilot keeps its sessions inside its home
// (assumed from the CLI's layout, not measured: ticket 09 lists the files).
const sessionStateDirectory = "session-state"

// maxRecordBytes bounds one copy of the session state.
const maxRecordBytes = 64 << 20

// recordedExtensions are the files of the session state a record copies.
var recordedExtensions = []string{".jsonl", ".json", ".md", ".log"}

// unrecordedNames are parts of a file name that keep it out of a record,
// whatever its extension: configuration and anything that could hold a
// credential.
var unrecordedNames = []string{"config", "setting", "token", "auth", "credential", "secret", "key", "password", "cookie", "session-store"}

// sessionRecord is the file a record writes: the copied files by their path
// in the home.
type sessionRecord struct {
	Kind      string         `json:"kind"`
	SessionID string         `json:"session_id"`
	Note      string         `json:"note"`
	Files     []recordedFile `json:"files"`
}

type recordedFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// recordNote says what the copy is and is not.
const recordNote = "A copy of the Copilot CLI session state from the worker's COPILOT_HOME, from an allow list of files: " +
	"no configuration, no settings, nothing named like a token. It is not sanitized and holds the session's tool output."

// KeepRecord copies the session state of the worker's home into one file in
// directory. It works also after the process ended, since the home stays
// until the worker's sessions are deleted.
func (s *Session) KeepRecord(_ context.Context, directory, name string) (worker.RuntimeRecord, error) {
	record := worker.RuntimeRecord{Kind: worker.RecordExport, At: time.Now()}
	files, err := sessionStateFiles(s.home)
	if err != nil {
		return record, err
	}
	if len(files) == 0 {
		return record, errors.New("the Copilot CLI wrote no session state into the worker's home")
	}

	data, err := json.MarshalIndent(sessionRecord{Kind: "copilot-session-state", SessionID: s.sessionID, Note: recordNote, Files: files}, "", "  ")
	if err != nil {
		return record, err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return record, fmt.Errorf("create the runtime records directory: %w", err)
	}
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return record, fmt.Errorf("save the Copilot CLI session state: %w", err)
	}
	record.Path = path
	return record, nil
}

// sessionStateFiles reads the allowed files below the home's session state.
func sessionStateFiles(home string) ([]recordedFile, error) {
	root := filepath.Join(home, sessionStateDirectory)
	var files []recordedFile
	total := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == root {
				return fs.SkipAll
			}
			return err
		}
		if !entry.Type().IsRegular() || !recordable(entry.Name()) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if total += len(data); total > maxRecordBytes {
			return fmt.Errorf("the Copilot CLI session state is larger than %d MiB", maxRecordBytes>>20)
		}
		relative, _ := filepath.Rel(home, path)
		files = append(files, recordedFile{Path: relative, Content: string(data)})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the Copilot CLI session state: %w", err)
	}
	return files, nil
}

// recordable reports whether a file of the session state may be copied.
func recordable(name string) bool {
	lower := strings.ToLower(name)
	for _, part := range unrecordedNames {
		if strings.Contains(lower, part) {
			return false
		}
	}
	for _, extension := range recordedExtensions {
		if strings.HasSuffix(lower, extension) {
			return true
		}
	}
	return false
}
