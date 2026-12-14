package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func TestWritingWorkerQuarantineNotesKeepRepositoryAndGlobalIgnores(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\texcludesFile = ~/ignore\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "ignore"), []byte(".env\n"), 0600); err != nil {
		t.Fatal(err)
	}

	f, tree := startChangesFixture(t)
	commonConfig := filepath.Join(tree.CommonDir, "config")
	before, err := os.ReadFile(commonConfig)
	if err != nil {
		t.Fatal(err)
	}
	target, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tree.Path, "data[1]*")
	noteDir := link + sandbox.QuarantineSuffix
	visible := "data1-other" + sandbox.QuarantineSuffix
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".env", visible} {
		if err := os.WriteFile(filepath.Join(tree.Path, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}

	f.testEvent("completed", "true", nil)

	contents, err := os.ReadFile(filepath.Join(noteDir, "README.txt"))
	if err != nil || !strings.Contains(string(contents), target) {
		t.Errorf("quarantine note = %q, want the link target %q: %v", contents, target, err)
	}
	after, err := os.ReadFile(commonConfig)
	if err != nil || string(after) != string(before) {
		t.Errorf("quarantining the link changed the shared Git config: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(tree.GitDir, "config.worktree")); !os.IsNotExist(err) {
		t.Errorf("quarantining the link wrote a worktree Git config: %v", err)
	}
	for _, mode := range []string{"normal", "all"} {
		status, err := gitOutput(t.Context(), tree.Path, "status", "--porcelain", "--untracked-files="+mode)
		if err != nil || status != "?? "+visible {
			t.Errorf("worker status (%s) = %q, want only %q: %v", mode, status, visible, err)
		}
	}
	if _, err := gitOutput(t.Context(), tree.Path, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	staged, err := gitOutput(t.Context(), tree.Path, "diff", "--cached", "--name-only")
	if err != nil || staged != visible {
		t.Errorf("git add -A staged %q, want only %q: %v", staged, visible, err)
	}

	if err := os.RemoveAll(noteDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(noteDir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	status, err := gitOutput(t.Context(), tree.Path, "--literal-pathspecs", "status", "--porcelain", "--", filepath.Base(noteDir))
	if err != nil || !strings.HasPrefix(status, "?? ") {
		t.Errorf("worker status = %q, want the re-created path visible: %v", status, err)
	}
	finishChangesFixture(t, f)
}

func TestWritingWorkerBareRepositoryIsQuarantinedAfterToolCallsAndAtTheEnd(t *testing.T) {
	f, tree := startChangesFixture(t)
	quarantined := func(dir string) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(dir, "HEAD")); err == nil {
			t.Errorf("%s still has its HEAD", dir)
		}
		if _, err := os.Lstat(filepath.Join(dir, "HEAD"+sandbox.QuarantineSuffix)); err != nil {
			t.Errorf("%s has no quarantined HEAD: %v", dir, err)
		}
	}

	afterTool := filepath.Join(tree.Path, "after-tool")
	plantBareRepository(t, afterTool)
	f.req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "write", Kind: "exec", Call: "true", Status: "completed"})
	quarantined(afterTool)

	atEnd := filepath.Join(tree.Path, "at-end")
	plantBareRepository(t, atEnd)
	finishChangesFixture(t, f)
	quarantined(atEnd)

	if found := sandbox.NestedRepository(tree.Path); found != "" {
		t.Errorf("nested repository left at %s", found)
	}
}

// A Copilot worker writes in its home in the state directory, so a link to
// there could lead git into a repository it plants later.
func TestLinkIntoACopilotHomeIsReplaced(t *testing.T) {
	f, tree := startChangesFixture(t)
	private := filepath.Join(copilot.Homes(f.service.stateDir), "worker-b", "commands", "cache")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	// The test's state directory must not count as a temporary directory,
	// which workers write anyway.
	t.Setenv("TMPDIR", t.TempDir())
	link := filepath.Join(tree.Path, "data")
	if err := os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}

	f.testEvent("completed", "true", nil)

	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("the link into the Copilot home stayed: %v", err)
	}
	if _, err := os.Stat(link + sandbox.QuarantineSuffix); err != nil {
		t.Errorf("the link left no note: %v", err)
	}
}
