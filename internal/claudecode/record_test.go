//go:build darwin

package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Claude Code keeps its transcript itself; the service names its path and
// copies nothing.
func TestKeepRecordNamesTheTranscriptOfTheSession(t *testing.T) {
	projects := t.TempDir()
	folder := filepath.Join(projects, "-Users-me-repo")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(folder, "session-1.jsonl")
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := &Session{id: "session-1", launch: launcher{projects: projects}}

	record, err := session.KeepRecord(t.Context(), t.TempDir(), "unused.json")
	if err != nil {
		t.Fatal(err)
	}

	if record.Kind != "transcript" || record.Path != transcript {
		t.Fatalf("record = %+v, want the transcript %s", record, transcript)
	}
}

// A transcript that is not there is reported with where it was looked for,
// not guessed.
func TestKeepRecordReportsAMissingTranscript(t *testing.T) {
	projects := t.TempDir()
	session := &Session{id: "session-1", launch: launcher{projects: projects}}

	record, err := session.KeepRecord(t.Context(), t.TempDir(), "unused.json")

	if err == nil || !strings.Contains(err.Error(), "session-1.jsonl") || !strings.Contains(err.Error(), projects) {
		t.Fatalf("missing transcript = %v", err)
	}
	if record.Kind != "transcript" || record.Path != "" {
		t.Fatalf("record = %+v", record)
	}
}
