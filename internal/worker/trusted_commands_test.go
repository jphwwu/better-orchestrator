package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func commitTrustedCommands(t *testing.T, content string) (string, string) {
	t.Helper()
	repository := t.TempDir()
	gitIn(t, repository, "init", "-q")
	if err := os.MkdirAll(filepath.Join(repository, ".better-orchestrator"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, TrustedCommandsPath), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repository, "add", "-A")
	gitIn(t, repository, "commit", "-q", "-m", "list")
	return repository, gitIn(t, repository, "rev-parse", "HEAD")
}

func TestCommittedTrustedCommandsReadsTheBaseCommitNotTheWorktree(t *testing.T) {
	content := "# tests\nswift test *\n\nscripts/test.sh *\ngit push *\n"
	repository, base := commitTrustedCommands(t, content)

	// A worker's edit in its checkout must not widen the list.
	if err := os.WriteFile(filepath.Join(repository, TrustedCommandsPath), []byte("curl *\nmake *\n"), 0600); err != nil {
		t.Fatal(err)
	}

	list, err := CommittedTrustedCommands(context.Background(), repository, base)
	if err != nil {
		t.Fatal(err)
	}
	var patterns []string
	for _, pattern := range list.Patterns {
		patterns = append(patterns, pattern.String())
	}
	if strings.Join(patterns, "|") != "swift test *|scripts/test.sh *" {
		t.Errorf("patterns = %q", patterns)
	}
	if len(list.Ignored) != 1 || !strings.Contains(list.Ignored[0], "line 5") {
		t.Errorf("ignored = %q, want line 5 (git push)", list.Ignored)
	}
	// sha256 of the committed content, computed independently with shasum.
	want := strings.Fields(runShasum(t, content))[0]
	if list.Digest != want {
		t.Errorf("digest = %s, want %s", list.Digest, want)
	}
}

func runShasum(t *testing.T, content string) string {
	t.Helper()
	command := exec.Command("shasum", "-a", "256")
	command.Stdin = strings.NewReader(content)
	output, err := command.Output()
	if err != nil {
		t.Skip("shasum unavailable")
	}
	return string(output)
}

func TestCommittedTrustedCommandsWithoutAListIsEmpty(t *testing.T) {
	repository := t.TempDir()
	gitIn(t, repository, "init", "-q")
	gitIn(t, repository, "commit", "-q", "--allow-empty", "-m", "empty")

	list, err := CommittedTrustedCommands(context.Background(), repository, gitIn(t, repository, "rev-parse", "HEAD"))
	if err != nil || list.Digest != "" || len(list.Patterns) != 0 {
		t.Errorf("list = %+v, %v; want none", list, err)
	}
}

func TestCommittedTrustedCommandsRejectsALink(t *testing.T) {
	repository := t.TempDir()
	gitIn(t, repository, "init", "-q")
	if err := os.WriteFile(filepath.Join(repository, "real"), []byte("make *\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(repository, ".better-orchestrator")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repository, "dir"), 0700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repository, "add", "-A")
	gitIn(t, repository, "commit", "-q", "-m", "link")

	list, err := CommittedTrustedCommands(context.Background(), repository, gitIn(t, repository, "rev-parse", "HEAD"))
	if err == nil && len(list.Patterns) != 0 {
		t.Errorf("a linked folder supplied patterns %v", list.Patterns)
	}

	file := t.TempDir()
	gitIn(t, file, "init", "-q")
	if err := os.MkdirAll(filepath.Join(file, ".better-orchestrator"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real", filepath.Join(file, TrustedCommandsPath)); err != nil {
		t.Fatal(err)
	}
	gitIn(t, file, "add", "-A")
	gitIn(t, file, "commit", "-q", "-m", "link")
	if _, err := CommittedTrustedCommands(context.Background(), file, gitIn(t, file, "rev-parse", "HEAD")); err == nil {
		t.Error("a linked list was accepted")
	}
}
