package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

// maxRecordEntries bounds how many files and directories one copy looks at.
const maxRecordEntries = 20_000

// sessionStateFiles reads the allowed files below the home's session state.
// The worker's commands write in parts of it, so nothing in there is trusted:
// no link is followed, nothing but a regular file with one name is read, and no
// more than maxRecordBytes of all of them.
func sessionStateFiles(home string) ([]recordedFile, error) {
	root, err := os.OpenRoot(filepath.Join(home, sessionStateDirectory))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the Copilot CLI session state: %w", err)
	}
	defer root.Close()

	var files []recordedFile
	entries, left := 0, int64(maxRecordBytes)
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entries++; entries > maxRecordEntries {
			return fmt.Errorf("the Copilot CLI session state has more than %d entries", maxRecordEntries)
		}
		if !entry.Type().IsRegular() || !recordable(entry.Name()) {
			return nil
		}
		data, regular, err := readRecordedFile(root, name, left)
		if err != nil || !regular {
			return err
		}
		if left -= int64(len(data)); left < 0 {
			return fmt.Errorf("the Copilot CLI session state is larger than %d MiB", maxRecordBytes>>20)
		}
		files = append(files, recordedFile{Path: filepath.Join(sessionStateDirectory, name), Content: string(data)})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the Copilot CLI session state: %w", err)
	}
	return files, nil
}

// readRecordedFile reads at most one byte more than limit. A file that became
// something else since the directory was read is left out, and so is another
// name of a file elsewhere.
func readRecordedFile(root *os.Root, name string, limit int64) (data []byte, regular bool, err error) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !info.Mode().IsRegular() || !ok || stat.Nlink != 1 {
		return nil, false, nil
	}
	data, err = io.ReadAll(io.LimitReader(file, limit+1))
	return data, true, err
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
