package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	t.Parallel()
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
	// A private service below the user state root.
	root := t.TempDir()
	f.service.stateDir = filepath.Join(root, SessionsDirectory, "own")
	f.service.workerProfilesDirectory = root
	// The test's directories must not count as temporary directories, which
	// workers write anyway.
	t.Setenv("TMPDIR", t.TempDir())
	private := filepath.Join("worker-b", "commands", "cache")
	existing := filepath.Join(copilot.Homes(filepath.Join(root, SessionsDirectory, "running")), private)
	for _, directory := range []string{existing, filepath.Join(root, SessionsDirectory, "quiet")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	replaced := map[string]string{
		"own":                     filepath.Join(copilot.Homes(f.service.stateDir), private),
		"shared-service":          filepath.Join(copilot.Homes(root), private),
		"session-with-homes":      existing,
		"session-without-homes":   filepath.Join(copilot.Homes(filepath.Join(root, SessionsDirectory, "quiet")), private),
		"session-that-comes-late": filepath.Join(copilot.Homes(filepath.Join(root, SessionsDirectory, "later")), private),
		"in-other-letters":        filepath.Join(root, SessionsDirectory, "later", "Copilot-Home", private),
	}
	// What has nothing to do with Copilot stays as it was.
	kept := map[string]string{
		"missing-elsewhere": filepath.Join(root, "other", "missing"),
		"session-itself":    filepath.Join(root, SessionsDirectory, "quiet"),
	}
	for _, links := range []map[string]string{replaced, kept} {
		for name, target := range links {
			if err := os.Symlink(target, filepath.Join(tree.Path, name)); err != nil {
				t.Fatal(err)
			}
		}
	}

	f.testEvent("completed", "true", nil)

	for name := range replaced {
		link := filepath.Join(tree.Path, name)
		if _, err := os.Lstat(link); !os.IsNotExist(err) {
			t.Errorf("%s: the link into the Copilot home stayed: %v", name, err)
		}
		if _, err := os.Stat(link + sandbox.QuarantineSuffix); err != nil {
			t.Errorf("%s: the link left no note: %v", name, err)
		}
	}
	for name := range kept {
		if _, err := os.Lstat(filepath.Join(tree.Path, name)); err != nil {
			t.Errorf("%s: the link was replaced: %v", name, err)
		}
	}
}

func startWriterWithGitlink(t *testing.T) (*changesFixture, *Worktree) {
	t.Helper()
	repo := initStartupTestRepository(t)
	gitFixture(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", initStartupTestRepository(t), "libs/module")
	gitFixture(t, repo, "commit", "-qm", "Pin a submodule")
	return startChangesInRepository(t, repo)
}

func TestWriterWarnsAboutMissingSubmodulesBeforeItsFirstStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(*testing.T) (*changesFixture, *Worktree)
		want  bool
	}{
		{"gitlink", startWriterWithGitlink, true},
		{"ordinary checkout", startChangesFixture, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := tc.start(t)
			status, err := f.service.Status(f.receipt.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			for recipient, text := range map[string]string{
				"worker":      f.req.Task,
				"coordinator": status.CoordinatorResult(false).SubmoduleWarning,
			} {
				if strings.Contains(text, "submodule") != tc.want || strings.Contains(text, "quarantine") != tc.want {
					t.Errorf("%s before the first tool call: %q, want warning %t", recipient, text, tc.want)
				}
			}
			finishChangesFixture(t, f)
		})
	}
}

func TestWriterWarnsAboutMissingSubmodulesWhenChangesCannotBeHashed(t *testing.T) {
	t.Parallel()
	f, tree := startWriterWithGitlink(t)
	finishChangesFixture(t, f)
	if err := os.WriteFile(filepath.Join(tree.Path, "unreadable"), []byte("private"), 0000); err != nil {
		t.Fatal(err)
	}
	next, err := f.service.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Continue"}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-f.started:
		status, err := f.service.Status(next.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		warning := status.CoordinatorResult(false).SubmoduleWarning
		if !status.Revision.Unavailable || status.Revision.Changes != "" || !strings.Contains(warning, "quarantine") ||
			!strings.Contains(req.Task, warning) {
			t.Fatalf("revision %+v, status warning %q, prompt %q", status.Revision, warning, req.Task)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("writer never received the follow-up")
	}
}

func TestChangesExplainSubmoduleQuarantineAfterHostInitialization(t *testing.T) {
	t.Parallel()
	f, tree := startWriterWithGitlink(t)
	gitFixture(t, tree.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	f.testEvent(completed, "true", nil)

	const path = "libs/module/.git"
	if _, err := os.Stat(filepath.Join(tree.Path, path+sandbox.QuarantineSuffix)); err != nil {
		t.Fatal(err)
	}
	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	denials := status.CoordinatorResult(false).Approvals
	if len(denials) != 1 || denials[0].Command != path || !strings.Contains(denials[0].Reason, "outside the sandbox") {
		t.Errorf("quarantine during the request: %+v", denials)
	}
	result := finishChangesFixture(t, f)
	changes := inspectChanges(t, f.service, result.RequestID, true)
	for _, revision := range []RequestRevision{changes.FinishedRevision, changes.Worktree.Revision} {
		if !revision.TreeUnavailable || !strings.Contains(revision.TreeError, "nonempty uninitialized submodule") {
			t.Errorf("expected a diagnosis for files left in the submodule: %+v", revision)
		}
	}
	if len(changes.Quarantined) != 1 || changes.Quarantined[0].Path != path ||
		!strings.Contains(changes.Quarantined[0].Reason, "outside the sandbox") {
		t.Errorf("quarantine in changes: %+v", changes.Quarantined)
	}
}

func TestCanceledWriterStillReportsFinalSubmoduleQuarantine(t *testing.T) {
	t.Parallel()
	f, tree := startWriterWithGitlink(t)
	gitFixture(t, tree.Path, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}
	close(f.finish)
	result, err := f.service.Wait(t.Context(), f.receipt.RequestID)
	if err != nil || result.Status != canceled {
		t.Fatalf("cancel: %s (%v)", result.Status, err)
	}
	changes := inspectChanges(t, f.service, result.RequestID, false)
	if len(changes.Quarantined) != 1 || changes.Quarantined[0].Path != "libs/module/.git" {
		t.Errorf("quarantine on cancellation: %+v", changes.Quarantined)
	}
}

func TestIncompleteQuarantineFailsWithoutExposingFilesystemErrors(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	const name = "private-directory"
	dir := filepath.Join(tree.Path, name)
	if err := os.Mkdir(dir, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	close(f.finish)
	result, err := f.service.Wait(t.Context(), f.receipt.RequestID)
	if err != nil || result.Status != failed || !strings.Contains(result.Error, "quarantine") ||
		strings.Contains(result.Error, name) || strings.Contains(result.Error, tree.Path) {
		t.Errorf("incomplete quarantine: %s (%v): %q", result.Status, err, result.Error)
	}
}
