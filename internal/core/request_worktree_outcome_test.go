package core

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func assertWorktreeOutcome(t *testing.T, result any, commits, uncommitted, outcome string) {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"commits": commits, "uncommitted": uncommitted, "worktree_outcome": outcome} {
		if got := string(fields[key]); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestFinishedWriterReportsCommitsForEachRequest(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	writeWIPFile(t, tree, "tracked", "worker delivery")
	gitFixture(t, tree.Path, "add", "tracked")
	gitFixture(t, tree.Path, "commit", "-qm", "Worker delivery")
	f.finish <- struct{}{}
	first, err := f.service.WaitStatus(t.Context(), f.receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	assertWorktreeOutcome(t, first.CoordinatorResult(false), "1", "false", "")

	for _, reset := range []bool{false, true} {
		next, err := f.service.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Follow up"}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		<-f.started
		if reset {
			gitFixture(t, tree.Path, "reset", "--hard", "HEAD^")
		}
		writeWIPFile(t, tree, "untracked", "second turn")
		f.finish <- struct{}{}
		wait, err := f.service.WaitStatus(t.Context(), next.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		commits, outcome := "0", ""
		if reset {
			commits, outcome = "", `"unknown"`
		}
		assertWorktreeOutcome(t, wait.CoordinatorResult(false), commits, "true", outcome)
		assertWorktreeOutcome(t, wait.CoordinatorBundleResult(false), commits, "true", outcome)

		gitFixture(t, tree.Path, "clean", "-f")
		status, err := f.service.Status(next.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		assertWorktreeOutcome(t, status.CoordinatorResult(false), commits, "true", outcome)
		assertWorktreeOutcome(t, f.service.Snapshot().Requests[next.RequestID], commits, "true", outcome)
	}
}

func TestFinishedWriterSkipsBaseMerge(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	repo := f.service.Snapshot().Workers[0].Repository
	gitFixture(t, repo, "commit", "--allow-empty", "-qm", "Base update")
	gitFixture(t, tree.Path, "merge", "--no-ff", "-m", "Merge the base", tree.BaseRef)
	assertWorktreeOutcome(t, finishChangesFixture(t, f), "0", "false", "")
}

func TestFinishedWriterReportsAnUnsafeWorktreeAsUnknown(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.backends.Register(worker.Codex, unsafeFinishBackend{})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Role: writing, Task: "Write"})
	if err != nil {
		t.Fatal(err)
	}
	status, err := service.WaitStatus(t.Context(), receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != failed || !strings.Contains(status.Error, "process still running") {
		t.Fatalf("status = %s, error = %s", status.Status, status.Error)
	}
	assertWorktreeOutcome(t, status.CoordinatorResult(false), "", "", `"unknown"`)
}

type unsafeFinishBackend struct{ silenceBackend }
type unsafeFinishSession struct{ worker.Session }

func (unsafeFinishBackend) Run(_ worker.Session, _ worker.Request) (worker.Session, string, error) {
	return unsafeFinishSession{}, "", nil
}

func (unsafeFinishSession) EndWorkerProcesses() error { return errors.New("process still running") }
func (unsafeFinishSession) Reusable() bool            { return false }
func (unsafeFinishSession) Close()                    {}

// With a WIP commit nobody is sure of, nobody knows whose commits the branch
// has.
func TestOutcomeIsUnknownWithAnUncertainWIPCommit(t *testing.T) {
	t.Parallel()
	for _, message := range []string{unnamedWIPMessage, uncertainWIPMessage} {
		outcome := captureRequestWorktreeOutcome(t.Context(), Worker{Role: writing, Worktree: &Worktree{}},
			Request{Revision: RequestRevision{Head: "a"}, WIPMessage: message}, RequestRevision{Head: "a"}, false)
		if outcome.WorktreeOutcome != "unknown" || outcome.Commits != nil {
			t.Errorf("%q = %+v, want unknown commits", message, outcome)
		}
	}
}
