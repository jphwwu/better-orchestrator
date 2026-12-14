package core

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

// newCopilotWriterFixture is newCopilotFixture with writers, which only tests
// can start yet.
func newCopilotWriterFixture(t *testing.T, scenario ...string) *copilotFixture {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the Git broker requires macOS")
	}
	copilot.EnableWritersForTest(t)
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(name, "fixture")
	}
	f := newCopilotFixture(t, scenario...)
	t.Cleanup(func() {
		// A test that fails leaves closed directories behind.
		parents, _ := filepath.Glob(f.stateDir + "/worktrees/*")
		for _, parent := range parents {
			_ = os.Chmod(parent, 0o700)
		}
	})
	return f
}

func (f *copilotFixture) startWriter(t *testing.T, steps ...copilottest.Step) Receipt {
	t.Helper()
	receipt, err := f.service.Start(StartInput{Repository: f.repo, Runtime: RuntimeCopilot, Role: writing, Model: "gpt-6.2-sol", Task: copilottest.Steps(steps...)})
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func (f *copilotFixture) worktree(t *testing.T, workerID string) Worktree {
	t.Helper()
	f.service.mu.Lock()
	defer f.service.mu.Unlock()
	run, err := f.service.workerLocked(workerID)
	if err != nil || run.worker.Worktree == nil {
		t.Fatalf("worker %s has no worktree: %v", workerID, err)
	}
	return *run.worker.Worktree
}

func TestCopilotWriterEditsAndCommitsAndItsChangesShow(t *testing.T) {
	f := newCopilotWriterFixture(t)
	// The fake writes a relative path in the checkout, whose name the test
	// does not know yet.
	receipt := f.startWriter(t,
		copilottest.Step{Run: "echo hello > hello.txt"},
		copilottest.Step{Git: "git add hello.txt"},
		copilottest.Step{Git: "git commit -m 'feat: say hello'"},
		copilottest.Step{Git: "git push origin main"},
		copilottest.Step{Run: "git tag v1"},
		copilottest.Step{Run: "test -f hello.txt"},
	)
	status := f.wait(t, receipt.RequestID)
	if status.Status != "completed" {
		t.Fatalf("request = %s %q %s", status.Status, status.Reply, status.Error)
	}

	changes, err := f.service.InspectRequestChanges(t.Context(), receipt.RequestID, true)
	if err != nil {
		t.Fatal(err)
	}
	if shown, err := json.Marshal(changes); err != nil || !strings.Contains(string(shown), "+hello") || !strings.Contains(string(shown), "hello.txt") {
		t.Errorf("changes = %+v, want the committed file", changes)
	}
	tree := f.worktree(t, receipt.WorkerID)
	subjects, err := exec.Command("git", "-C", tree.Path, "log", "--format=%s", tree.BaseCommit+"..").Output()
	if err != nil || string(subjects) != "feat: say hello\n" {
		t.Errorf("commits = %q, %v; want exactly one", subjects, err)
	}

	outcomes := map[string]Outcome{}
	reasons := map[string]string{}
	f.service.mu.Lock()
	groups, _, _ := f.service.requests[receipt.RequestID].request.outcomes()
	f.service.mu.Unlock()
	for _, group := range groups {
		outcomes[group.Call], reasons[group.Call] = group.Outcome, group.OutcomeReason
	}
	for call, want := range map[string]Outcome{
		"git commit -m 'feat: say hello'": OutcomeRan, "git push origin main": OutcomeRefusedByPolicy, "git tag v1": OutcomeRefusedByPolicy, "test -f hello.txt": OutcomeRan,
	} {
		if outcomes[call] != want || want == OutcomeRefusedByPolicy && !strings.Contains(reasons[call], "`git ") {
			t.Errorf("%s = %q (%s), want %q", call, outcomes[call], reasons[call], want)
		}
	}
}

// The worktree lies in a directory of its own that only the service opens.
func TestCopilotWritersWorktreeHasAClosedParentUntilItIsRemoved(t *testing.T) {
	f := newCopilotWriterFixture(t)
	first := f.startWriter(t, copilottest.Step{Run: "true"})
	second := f.startWriter(t, copilottest.Step{Run: "true"})
	f.wait(t, first.RequestID)
	f.wait(t, second.RequestID)

	tree := f.worktree(t, first.WorkerID)
	root, err := f.service.worktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, first.WorkerID)
	if tree.Path != filepath.Join(parent, first.WorkerID) {
		t.Fatalf("worktree = %s", tree.Path)
	}
	if err := os.Rename(tree.Path, filepath.Join(t.TempDir(), "moved")); !errors.Is(err, os.ErrPermission) {
		t.Errorf("moving the worktree = %v", err)
	}
	if info, err := os.Stat(root); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the worktree root = %v, %v", info, err)
	}

	if err := f.service.CloseWorker(t.Context(), first.WorkerID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree.Path); err == nil {
		preview, err := f.service.PreviewCleanup(first.WorkerID)
		if err != nil || preview.Blocked != "" {
			t.Fatalf("cleanup preview = %+v, %v", preview, err)
		}
		if _, err := f.service.RemoveWorktree(first.WorkerID, preview.Token); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the worktree's directory stayed: %v", err)
	}
	other := f.worktree(t, second.WorkerID)
	if info, err := os.Stat(filepath.Dir(other.Path)); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the other worker's directory = %v, %v; want it closed", info, err)
	}
}

func TestFailedCopilotWriterStartLeavesNoWorktree(t *testing.T) {
	f := newCopilotWriterFixture(t, copilottest.ToolNeedsAuth)
	receipt := f.startWriter(t, copilottest.Step{Run: "true"})
	status := f.wait(t, receipt.RequestID)
	if status.Status != "failed" || !strings.Contains(status.Error, "Git tool") {
		t.Fatalf("request = %s %s, want the reason", status.Status, status.Error)
	}
	root, err := f.service.worktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("the worktree root holds %v, %v", entries, err)
	}
}

// What a crash leaves between two steps of a start is found again.
func TestLeftoverOfACopilotWritersStartIsFoundInItsDirectory(t *testing.T) {
	f := newCopilotWriterFixture(t)
	root, err := f.service.worktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	record := Worker{ID: "worker_crashed", Role: writing, Runtime: RuntimeCopilot, Repository: f.repo}

	// Only the directory around the worktree.
	if err := os.MkdirAll(filepath.Join(root, record.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	if tree, gone := f.service.leftoverStartWorktree(record); tree != nil || !gone {
		t.Errorf("leftover = %+v, %v; want nothing left", tree, gone)
	}

	tree, err := f.service.createWorktreeWithParent(t.Context(), f.repo, record.ID, worktreeBase{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if found, _ := f.service.leftoverStartWorktree(record); found == nil || found.Path != tree.Path {
		t.Fatalf("leftover = %+v, want %s", found, tree.Path)
	}
	if err := f.service.rollBackStart(&record); err != nil || !record.WorktreeRemoved {
		t.Fatalf("rollback = %v, removed %v", err, record.WorktreeRemoved)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("the worktree root holds %v, %v", entries, err)
	}
}

func TestOtherWritersKeepTheirWorktreeInTheRoot(t *testing.T) {
	f := newCopilotWriterFixture(t)
	for _, name := range []Runtime{RuntimeCodex, RuntimeClaudeCode, RuntimeOpenCode, ""} {
		if f.service.closesWorktreeParent(name) {
			t.Errorf("a %q writer gets a directory around its worktree", name)
		}
	}
	if !f.service.closesWorktreeParent(RuntimeCopilot) {
		t.Error("a Copilot writer gets none")
	}
	if got := worktreeRootOf("/state/worktrees/worker_a"); got != "/state/worktrees" {
		t.Errorf("root = %s", got)
	}
	if got := worktreeRootOf("/state/worktrees/worker_a/worker_a"); got != "/state/worktrees" {
		t.Errorf("root = %s", got)
	}
}
