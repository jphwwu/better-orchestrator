package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func commitSimulatorTests(t *testing.T, content string) (string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	repository := t.TempDir()
	gitIn(t, repository, "init", "-q")
	if err := os.MkdirAll(filepath.Join(repository, ".better-orchestrator"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, SimulatorTestsPath), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repository, "add", "-A")
	gitIn(t, repository, "commit", "-q", "-m", "list")
	return repository, gitIn(t, repository, "rev-parse", "HEAD")
}

func patternTexts(list SimulatorTests) string {
	var patterns []string
	for _, pattern := range list.Patterns {
		patterns = append(patterns, pattern.String())
	}
	return strings.Join(patterns, "|")
}

// The list comes from the base commit; a worker's edit never widens it, and
// lines the rules refuse are ignored with their reason.
func TestCommittedSimulatorTestsReadsTheBaseCommitAndIgnoresRefusedLines(t *testing.T) {
	content := "# simulator tests\nxcodebuild test *\n\nxcrun simctl boot *\nsimctl spawn *\nxcodebuild build *\nxcodebuild test-without-building *\nswift test *\n"
	repository, base := commitSimulatorTests(t, content)
	if err := os.WriteFile(filepath.Join(repository, SimulatorTestsPath), []byte("xcodebuild archive *\nmake test *\n"), 0600); err != nil {
		t.Fatal(err)
	}

	list, err := CommittedSimulatorTests(context.Background(), repository, base)
	if err != nil {
		t.Fatal(err)
	}
	if got := patternTexts(list); got != "xcodebuild test *|xcodebuild test-without-building *" {
		t.Errorf("patterns = %q", got)
	}
	ignored := strings.Join(list.Ignored, "\n")
	for _, want := range []string{"line 4: xcrun", "line 5: simctl", "line 6: ", "line 8: "} {
		if !strings.Contains(ignored, want) {
			t.Errorf("ignored lines %q lack %q", list.Ignored, want)
		}
	}
	if len(list.Ignored) != 4 {
		t.Errorf("ignored = %q, want 4 lines", list.Ignored)
	}
	if !strings.Contains(ignored, "xcodebuild test") {
		t.Errorf("the reason for a non-test xcodebuild line does not say what is allowed: %q", list.Ignored)
	}
}

func TestCommittedSimulatorTestsRejectsALinkedList(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repository := t.TempDir()
	gitIn(t, repository, "init", "-q")
	if err := os.WriteFile(filepath.Join(repository, "real"), []byte("xcodebuild test *\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repository, ".better-orchestrator"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real", filepath.Join(repository, SimulatorTestsPath)); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repository, "add", "-A")
	gitIn(t, repository, "commit", "-q", "-m", "link")

	list, err := CommittedSimulatorTests(context.Background(), repository, gitIn(t, repository, "rev-parse", "HEAD"))
	if err == nil || len(list.Patterns) != 0 {
		t.Fatalf("a linked list was accepted: %+v, %v", list, err)
	}
	if !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("err = %v", err)
	}
}
