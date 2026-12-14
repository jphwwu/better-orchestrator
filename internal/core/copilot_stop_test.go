package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

// cancelOnce cancels the worker once its request wrote the file started.
func (f *copilotFixture) cancelOnce(t *testing.T, receipt Receipt, started string) RequestStatus {
	t.Helper()
	path := filepath.Join(f.worktree(t, receipt.WorkerID).Path, started)
	pollCondition(t, func() bool { _, err := os.Stat(path); return err == nil })
	if _, err := f.service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	return f.wait(t, receipt.RequestID)
}

func (f *copilotFixture) submit(t *testing.T, workerID, task string) RequestStatus {
	t.Helper()
	receipt, err := f.service.Submit(SubmitInput{WorkerID: workerID, Task: task}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	return f.wait(t, receipt.RequestID)
}

func (f *copilotFixture) subjects(t *testing.T, workerID string) []string {
	t.Helper()
	tree := f.worktree(t, workerID)
	text := gitFixture(t, tree.Path, "log", "--format=%s", tree.BaseCommit+"..")
	return strings.Split(text, "\n")
}

// loads counts the sessions Copilot restored.
func (f *copilotFixture) loads(t *testing.T) int {
	t.Helper()
	count := 0
	for _, line := range readLines(t, f.log) {
		if strings.HasPrefix(line, `{"load":`) {
			count++
		}
	}
	return count
}

func TestCanceledCopilotWriterLeavesAWIPCommitAndGoesOnInItsSession(t *testing.T) {
	f := newCopilotWriterFixture(t)
	receipt := f.startWriter(t,
		copilottest.Step{Run: "echo one > one.txt"},
		copilottest.Step{Run: "echo x > started.txt; sleep 60"},
	)
	stopped := f.cancelOnce(t, receipt, "started.txt")
	if stopped.Status != canceled || stopped.WIPCommit == "" || stopped.WIPMessage != "" {
		t.Fatalf("canceled request = %s, WIP %q %q, error %q", stopped.Status, stopped.WIPCommit, stopped.WIPMessage, stopped.Error)
	}
	tree := f.worktree(t, receipt.WorkerID)
	if files := gitFixture(t, tree.Path, "show", "--format=", "--name-only", stopped.WIPCommit); files != "one.txt\nstarted.txt" {
		t.Errorf("the WIP commit holds %q", files)
	}

	next := f.submit(t, receipt.WorkerID, copilottest.Steps(
		copilottest.Step{Run: "echo two > two.txt"}, copilottest.Step{Git: "git add two.txt"}, copilottest.Step{Git: "git commit -m 'feat: two'"}))
	if next.Status != completed {
		t.Fatalf("next request = %s %q", next.Status, next.Error)
	}
	if got := f.subjects(t, receipt.WorkerID); len(got) != 2 || got[0] != "feat: two" || !strings.HasPrefix(got[1], "WIP: ") {
		t.Errorf("commits = %q", got)
	}
	if f.starts(t) != 1 || strings.Contains(lastCopilotPrompt(t, f.log), "New request:") {
		t.Errorf("%d processes; want the session kept without excerpts", f.starts(t))
	}
}

func TestCopilotWritersBackgroundCommandEndsWithTheCancelAndTheSessionIsLoaded(t *testing.T) {
	f := newCopilotWriterFixture(t)
	receipt := f.startWriter(t,
		copilottest.Step{Run: "echo x > started.txt; sleep 60; echo late > late.txt", Sandboxed: true, Background: true},
		copilottest.Step{Run: "sleep 60"},
	)
	if stopped := f.cancelOnce(t, receipt, "started.txt"); stopped.Status != canceled || stopped.WIPCommit == "" {
		t.Fatalf("canceled request = %s %q, WIP %q %q", stopped.Status, stopped.Error, stopped.WIPCommit, stopped.WIPMessage)
	}
	next := f.submit(t, receipt.WorkerID, copilottest.Steps(copilottest.Step{Run: "echo two > two.txt"}))
	if next.Status != completed || f.starts(t) != 2 || f.loads(t) != 1 {
		t.Errorf("next request = %s %q with %d starts and %d loads, want the session restored", next.Status, next.Error, f.starts(t), f.loads(t))
	}
}

// A Copilot that does not answer the cancel is ended, and nobody knows what its
// session holds.
func TestCopilotWriterThatIgnoresTheCancelStartsFresh(t *testing.T) {
	f := newCopilotWriterFixture(t, copilottest.IgnoreCancel)
	receipt := f.startWriter(t, copilottest.Step{Run: "echo x > started.txt; sleep 60"})
	if stopped := f.cancelOnce(t, receipt, "started.txt"); stopped.Status != canceled || stopped.WIPCommit == "" {
		t.Fatalf("canceled request = %s %q, WIP %q %q", stopped.Status, stopped.Error, stopped.WIPCommit, stopped.WIPMessage)
	}
	next := f.submit(t, receipt.WorkerID, "Continue.")
	if next.Status != completed || f.starts(t) != 2 || f.loads(t) != 0 {
		t.Errorf("next request = %s %q with %d starts and %d loads, want a fresh session", next.Status, next.Error, f.starts(t), f.loads(t))
	}
	if prompt := lastCopilotPrompt(t, f.log); !strings.Contains(prompt, "started.txt") || !strings.HasSuffix(prompt, "Continue.") {
		t.Errorf("the fresh session got no excerpts:\n%s", prompt)
	}
}

// A turn that ended early, or with its process, leaves a WIP commit and what
// was committed before.
func TestFailedCopilotWriterLeavesItsCommitAndAWIPCommit(t *testing.T) {
	f := newCopilotWriterFixture(t)
	receipt := f.startWriter(t, copilottest.Step{Run: "true"})
	f.wait(t, receipt.RequestID)
	tree := f.worktree(t, receipt.WorkerID)
	failure := f.submit(t, receipt.WorkerID, copilottest.Steps(
		copilottest.Step{Run: "echo one > one.txt"}, copilottest.Step{Git: "git add one.txt"}, copilottest.Step{Run: "echo two > two.txt"},
		copilottest.Step{Git: "git commit -m 'feat: one'", ExitWhen: filepath.Join(tree.GitDir, "index.lock")},
	))
	if failure.Status != failed || failure.WIPCommit == "" {
		t.Fatalf("request = %s %q, WIP %q %q", failure.Status, failure.Error, failure.WIPCommit, failure.WIPMessage)
	}
	if got := f.subjects(t, receipt.WorkerID); len(got) != 2 || !strings.HasPrefix(got[0], "WIP: ") || got[1] != "feat: one" {
		t.Errorf("commits = %q, want the one Copilot did not hear about and the WIP commit", got)
	}
	changes, err := f.service.InspectRequestChanges(t.Context(), failure.RequestID, true)
	if shown, _ := json.Marshal(changes); err != nil || !strings.Contains(string(shown), "one.txt") || !strings.Contains(string(shown), "two.txt") {
		t.Errorf("changes = %s, %v", shown, err)
	}
	if next := f.submit(t, receipt.WorkerID, copilottest.Steps(copilottest.Step{Run: "echo three > three.txt"})); next.Status != completed {
		t.Errorf("request in a new process = %s %q", next.Status, next.Error)
	}
}

// After a restart the writer goes on in its stored session with a Git tool of
// the new process, and what Copilot replays enters no request.
func TestRestartedServiceRestoresACopilotWritersSession(t *testing.T) {
	f := newCopilotWriterFixture(t)
	receipt := f.startWriter(t, copilottest.Step{Run: "echo one > one.txt"})
	f.wait(t, receipt.RequestID)
	f.reopen(t, func() {})

	next := f.submit(t, receipt.WorkerID, copilottest.Steps(
		copilottest.Step{Git: "git add one.txt"}, copilottest.Step{Git: "git commit -m 'feat: one'"}))
	if next.Status != completed || f.loads(t) != 1 {
		t.Fatalf("request after the restart = %s %q, %d loads", next.Status, next.Error, f.loads(t))
	}
	if got := f.subjects(t, receipt.WorkerID); !slices.Equal(got, []string{"feat: one"}) {
		t.Errorf("commits = %q", got)
	}
	if prompt := lastCopilotPrompt(t, f.log); strings.Contains(prompt, "New request:") {
		t.Errorf("the restored session got excerpts:\n%s", prompt)
	}
	if strings.Contains(next.Reply, copilottest.ReplayedText) {
		t.Errorf("the reply holds the replayed conversation: %q", next.Reply)
	}
	f.service.mu.Lock()
	defer f.service.mu.Unlock()
	var calls []string
	for _, group := range f.service.requests[next.RequestID].request.ToolGroups {
		calls = append(calls, group.Call)
	}
	if slices.Contains(calls, "replayed step") || !slices.Contains(calls, "git commit -m 'feat: one'") {
		t.Errorf("steps = %q, want only those of the request", calls)
	}
}

func TestRestartHandsACopilotWorktreeToACopilotWorkerOnly(t *testing.T) {
	f := newCopilotWriterFixture(t)
	receipt := f.startWriter(t, copilottest.Step{Run: "echo one > one.txt"}, copilottest.Step{Run: "echo x > started.txt; sleep 60"})
	tree := f.worktree(t, receipt.WorkerID)
	pollCondition(t, func() bool { _, err := os.Stat(tree.Path + "/started.txt"); return err == nil })
	result, err := f.service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Model: "gpt-6-luna"})
	if err != nil || result.WorkerID == "" || result.WIPCommit == "" {
		t.Fatalf("restart = %+v, %v", result, err)
	}
	if status := f.wait(t, result.RequestID); status.Status != completed {
		t.Errorf("restarted request = %s %q", status.Status, status.Error)
	}
	if adopted := f.worktree(t, result.WorkerID); adopted.Path != tree.Path {
		t.Errorf("the new worker runs in %s, not in %s", adopted.Path, tree.Path)
	}
	if info, err := os.Stat(filepath.Dir(tree.Path)); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the directory around the worktree = %v, %v; want it closed", info, err)
	}
}

// Every check runs before the request is canceled.
func TestCopilotDoesNotTakeOverTheWorktreeOfAnotherRuntime(t *testing.T) {
	f := newHoldFixture(t, true)
	receipt := f.startWriter(t)
	pollCondition(t, func() bool { return f.backend.runs.Load() == 1 })
	copilot.EnableForTest(t)
	_, err := f.service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Runtime: RuntimeCopilot, Model: "gpt-6.2-sol"})
	branch := f.worktree(t, receipt.WorkerID).Branch
	if err == nil || !strings.Contains(err.Error(), "cannot take over") || !strings.Contains(err.Error(), "base "+branch) {
		t.Errorf("restart = %v, want a refusal that names the way out", err)
	}
	if status, err := f.service.Status(receipt.RequestID); err != nil || status.Status != working {
		t.Errorf("the request = %s, %v; want it to go on", status.Status, err)
	}
}

// A worker that cannot be restored keeps its worktree, in a directory that is
// closed again.
func TestRestartClosesTheDirectoryOfAWorkerItSetsAside(t *testing.T) {
	for name, damage := range map[string]func(f *copilotFixture, workerID string) error{
		"removal record": func(f *copilotFixture, workerID string) error {
			return os.WriteFile(filepath.Join(f.stateDir, worktreeRemovalFilename(workerID)), []byte("{"), 0o600)
		},
		"records that disagree": func(f *copilotFixture, workerID string) error {
			path := filepath.Join(f.stateDir, workerFilename(workerID))
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			changed := strings.Replace(string(data), `"request_ids":[`, `"request_ids":["request_missing",`, 1)
			if changed == string(data) {
				return errors.New("the worker's record names no requests")
			}
			return os.WriteFile(path, []byte(changed), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCopilotWriterFixture(t)
			receipt := f.startWriter(t, copilottest.Step{Run: "true"})
			f.wait(t, receipt.RequestID)
			tree := f.worktree(t, receipt.WorkerID)
			f.reopen(t, func() {
				if err := errors.Join(damage(f, receipt.WorkerID), os.Chmod(filepath.Dir(tree.Path), 0o700)); err != nil {
					t.Fatal(err)
				}
			})
			if !f.service.setAside[receipt.WorkerID] {
				t.Fatal("the worker was restored, so the test shows nothing")
			}
			if info, err := os.Stat(filepath.Dir(tree.Path)); err != nil || info.Mode().Perm() != 0o500 {
				t.Errorf("the directory around the worktree = %v, %v; want it closed", info, err)
			}
			if _, err := os.Stat(tree.Path); err != nil {
				t.Errorf("the worktree is gone: %v", err)
			}
		})
	}
}
