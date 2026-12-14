package copilot

import (
	"errors"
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

// Between the listing and the open, a command can put anything in a file's
// place.
func TestRecordedFileThatWasReplacedIsLeftOut(t *testing.T) {
	directory := t.TempDir()
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := errors.Join(syscall.Mkfifo(directory+"/pipe.json", 0o600), os.Symlink("pipe.json", directory+"/link.json")); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, name := range []string{"pipe.json", "link.json"} {
			if data, regular, _ := readRecordedFile(root, name, 10); regular || data != nil {
				t.Errorf("%s was read: %q", name, data)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the open waits for the other end of a pipe")
	}
}
