package copilot

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The worker's commands write in the session's files directory.
func TestSessionRecordReadsOnlyRegularFilesWithinItsLimit(t *testing.T) {
	home := t.TempDir()
	files := filepath.Join(home, sessionStateDirectory, "session", "files")
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := errors.Join(os.MkdirAll(files, 0o700), os.WriteFile(outside, []byte("not the session's"), 0o600),
		os.WriteFile(files+"/notes.md", []byte("kept"), 0o600), os.Symlink(outside, files+"/link.json"),
		os.Symlink(filepath.Dir(outside), files+"/directory"), os.Link(outside, files+"/linked.json"), syscall.Mkfifo(files+"/pipe.json", 0o600)); err != nil {
		t.Fatal(err)
	}
	read := func() ([]recordedFile, error) {
		t.Helper()
		type result struct {
			files []recordedFile
			err   error
		}
		done := make(chan result, 1)
		go func() { files, err := sessionStateFiles(home); done <- result{files, err} }()
		select {
		case result := <-done:
			return result.files, result.err
		case <-time.After(20 * time.Second):
			t.Fatal("the record hangs")
			return nil, nil
		}
	}
	found, err := read()
	if err != nil || len(found) != 1 || found[0] != (recordedFile{Path: "session-state/session/files/notes.md", Content: "kept"}) {
		t.Errorf("record = %+v, %v; want the one file of the session", found, err)
	}

	// A sparse file costs the worker nothing.
	large, err := os.Create(files + "/large.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(large.Truncate(1<<42), large.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "larger than 64 MiB") {
		t.Errorf("record = %v, want the limit", err)
	}
}

// listed is what a directory held when it was read.
type listed struct {
	fs.DirEntry
	name string
	mode fs.FileMode
}

func (l listed) Name() string      { return l.name }
func (l listed) IsDir() bool       { return l.mode.IsDir() }
func (l listed) Type() fs.FileMode { return l.mode.Type() }

// Between the listing and the open, a command can put anything in the place of
// a file or a directory.
func TestWhatWasReplacedSinceTheListingIsLeftOutWithoutWaiting(t *testing.T) {
	path, outside := t.TempDir(), t.TempDir()
	if err := errors.Join(syscall.Mkfifo(path+"/pipe", 0o600), syscall.Mkfifo(path+"/pipe.json", 0o600), os.WriteFile(outside+"/secret.json", []byte("x"), 0o600),
		os.Symlink(outside, path+"/link"), os.Symlink(outside+"/secret.json", path+"/link.json"), os.Mkdir(path+"/directory.json", 0o700)); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	walk := recordWalk{left: 10}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, entry := range []listed{
			{name: "pipe", mode: fs.ModeDir}, {name: "link", mode: fs.ModeDir}, {name: "gone", mode: fs.ModeDir},
			{name: "pipe.json"}, {name: "link.json"}, {name: "gone.json"}, {name: "directory.json"},
		} {
			if err := walk.entry(directory, "session", entry, 0); err != nil {
				t.Errorf("%s = %v, want it left out", entry.name, err)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the copy waits for the other end of a pipe")
	}
	if len(walk.files) != 0 {
		t.Errorf("read %+v", walk.files)
	}
}

// Empty files and directories cost the worker nothing either.
func TestSessionRecordStopsAtItsEntriesAndDepth(t *testing.T) {
	home := t.TempDir()
	wide := filepath.Join(home, sessionStateDirectory, "files")
	if err := os.MkdirAll(wide, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range maxRecordEntries {
		if err := os.Mkdir(fmt.Sprintf("%s/%d", wide, i), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sessionStateFiles(home); err == nil || !strings.Contains(err.Error(), "more than 20000 entries") {
		t.Errorf("wide = %v, want the limit", err)
	}

	home = t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, sessionStateDirectory, strings.Repeat("a/", maxRecordDepth+1)), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionStateFiles(home); err == nil || !strings.Contains(err.Error(), "deeper than") {
		t.Errorf("deep = %v, want the limit", err)
	}
}
