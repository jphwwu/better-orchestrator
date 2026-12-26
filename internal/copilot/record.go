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
	"golang.org/x/sys/unix"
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
	"no configuration, no settings, nothing named like a token. Keep it private. It includes prompts and tool output."

// KeepRecord copies the session state of the worker's home into one file in
// directory. It works also after the process ended, since the home stays
// until the worker's sessions are deleted.
func (s *Session) KeepRecord(_ context.Context, directory, name string) (worker.RuntimeRecord, error) {
	record := worker.RuntimeRecord{Kind: worker.RecordExport, At: time.Now()}
	if s.sessionID == "" {
		return record, errors.New("Copilot CLI has no session to export")
	}
	files, err := sessionFiles(s.home, s.sessionID)
	if err != nil {
		return record, s.imported.redactError(err)
	}
	if len(files) == 0 {
		return record, errors.New("the Copilot CLI wrote no session state into the worker's home")
	}

	for i := range files {
		content, err := s.recordContent(files[i])
		if err != nil {
			// A crash can tear the last event. Keep the other evidence,
			// but never return the unparsed file or parser input.
			content = "[omitted: invalid runtime record]"
		}
		files[i].Path = s.imported.diagnostic(files[i].Path)
		files[i].Content = content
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

func (s *Session) recordContent(file recordedFile) (string, error) {
	filter := s.imported.filter
	switch strings.ToLower(filepath.Ext(file.Path)) {
	case ".json":
		data, err := filter.Record([]byte(file.Content))
		return string(data), err
	case ".jsonl":
		return filter.RecordLines(file.Content)
	default:
		return filter.Text(file.Content), nil
	}
}

// maxRecordEntries and maxRecordDepth bound what one copy looks at, and
// recordBatch how many entries of a directory it holds at a time.
const (
	maxRecordEntries = 20_000
	maxRecordDepth   = 32
	recordBatch      = 256
)

// sessionStateFiles reads the allowed files below the home's session state.
// The worker's commands write in parts of it, so nothing in there is trusted:
// every directory and file is opened by its name in the open directory above
// it, without following a link and without waiting, and is checked once it is
// open. Only regular files with one name are read, and no more than
// maxRecordBytes of all of them.
func sessionStateFiles(home string) ([]recordedFile, error) {
	return sessionFiles(home, "")
}

func sessionFiles(home, sessionID string) ([]recordedFile, error) {
	walk := recordWalk{left: maxRecordBytes, sessionID: sessionID}
	root, err := openRecorded(unix.AT_FDCWD, filepath.Join(home, sessionStateDirectory), unix.O_DIRECTORY)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err == nil {
		err = walk.directory(root, sessionStateDirectory, 0)
	}
	if err != nil {
		return nil, fmt.Errorf("read the Copilot CLI session state: %w", err)
	}
	return walk.files, nil
}

// recordWalk is one copy: what it has and how much more it may read.
type recordWalk struct {
	sessionID string
	files     []recordedFile
	entries   int
	left      int64
}

// openRecorded opens name in the directory that parent has open.
func openRecorded(parent int, name string, flags int) (*os.File, error) {
	descriptor, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC|flags, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(descriptor), name), nil
}

// replaced reports that a name is gone or something else by now.
func replaced(err error) bool {
	return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EOPNOTSUPP)
}

// directory copies what is below the open directory and closes it.
func (w *recordWalk) directory(directory *os.File, path string, depth int) error {
	defer directory.Close()
	if depth > maxRecordDepth {
		return fmt.Errorf("the Copilot CLI session state is deeper than %d directories", maxRecordDepth)
	}
	for {
		entries, err := directory.ReadDir(recordBatch)
		for _, entry := range entries {
			if w.entries++; w.entries > maxRecordEntries {
				return fmt.Errorf("the Copilot CLI session state has more than %d entries", maxRecordEntries)
			}
			if depth == 0 && w.sessionID != "" && entry.Name() != w.sessionID {
				continue
			}
			if err := w.entry(directory, path, entry, depth); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (w *recordWalk) entry(directory *os.File, path string, entry fs.DirEntry, depth int) error {
	flags := 0
	switch {
	case entry.IsDir():
		flags = unix.O_DIRECTORY
	case !entry.Type().IsRegular() || !recordable(entry.Name()):
		return nil
	}
	file, err := openRecorded(int(directory.Fd()), entry.Name(), flags)
	if replaced(err) {
		return nil
	}
	if err != nil {
		return err
	}
	path = filepath.Join(path, entry.Name())
	if entry.IsDir() {
		return w.directory(file, path, depth+1)
	}

	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	// Another name of the file can lie where the worker may not read.
	if stat, ok := info.Sys().(*syscall.Stat_t); !info.Mode().IsRegular() || !ok || stat.Nlink != 1 {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(file, w.left+1))
	if err != nil {
		return err
	}
	if w.left -= int64(len(data)); w.left < 0 {
		return fmt.Errorf("the Copilot CLI session state is larger than %d MiB", maxRecordBytes>>20)
	}
	w.files = append(w.files, recordedFile{Path: path, Content: string(data)})
	return nil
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
