package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/worker"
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
	if f.starts(t) != 2 || f.loads(t) != 1 || strings.Contains(lastCopilotPrompt(t, f.log), "New request:") {
		t.Errorf("%d processes and %d loads; want the session in a second process, without excerpts", f.starts(t), f.loads(t))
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
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("service restarted %v", restarted), func(t *testing.T) { testIgnoredCancel(t, restarted) })
	}
}

func testIgnoredCancel(t *testing.T, restarted bool) {
	f := newCopilotWriterFixture(t, copilottest.IgnoreCancel)
	receipt := f.startWriter(t, copilottest.Step{Run: "echo x > started.txt; sleep 60"})
	if stopped := f.cancelOnce(t, receipt, "started.txt"); stopped.Status != canceled || stopped.WIPCommit == "" {
		t.Fatalf("canceled request = %s %q, WIP %q %q", stopped.Status, stopped.Error, stopped.WIPCommit, stopped.WIPMessage)
	}
	if restarted {
		f.reopen(t, func() {})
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

// handoverBackend looks at the process of the old worker when the new one
// opens.
type handoverBackend struct {
	copilot.Backend
	atOpen func() error
}

func (b handoverBackend) Open(ctx, startup context.Context, d worker.Descriptor, checkout, history string) (worker.Session, worker.OpenInfo, error) {
	if err := b.atOpen(); err != nil {
		return nil, worker.OpenInfo{}, err
	}
	return b.Backend.Open(ctx, startup, d, checkout, history)
}

// Also one whose request was canceled before its prompt went out, so that the
// cancel had nothing to end.
func TestOldCopilotHasEndedBeforeTheNewWorkerStartsInItsWorktree(t *testing.T) {
	for name, opens := range map[string]bool{"running turn": true, "before the prompt": true, "before the prompt, new worker fails": false} {
		t.Run(name, func(t *testing.T) {
			f := newCopilotWriterFixture(t)
			var receipt Receipt
			if name == "running turn" {
				receipt = f.startWriter(t, copilottest.Step{Run: "echo x > started.txt; sleep 60"})
				tree := f.worktree(t, receipt.WorkerID)
				pollCondition(t, func() bool { _, err := os.Stat(tree.Path + "/started.txt"); return err == nil })
			} else {
				first := f.startWriter(t, copilottest.Step{Run: "echo one > one.txt"})
				f.wait(t, first.RequestID)
				previous := afterRequestTaken
				t.Cleanup(func() { afterRequestTaken = previous })
				taken := make(chan struct{})
				var once sync.Once
				afterRequestTaken = func(_ *workerRun, request *requestRun) {
					once.Do(func() {
						close(taken)
						<-request.cancelContext.Done()
					})
				}
				next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Go on."}, Coordinator)
				if err != nil {
					t.Fatal(err)
				}
				<-taken
				receipt = next
			}
			note := filepath.Join(copilot.Homes(f.stateDir), receipt.WorkerID, "copilot-process.pid")
			if _, err := os.Stat(note); err != nil {
				t.Fatalf("the old Copilot has no note: %v", err)
			}
			opened := make(chan error, 1)
			f.service.backends.Register(worker.Runtime(RuntimeCopilot), handoverBackend{f.service.copilotBackend(), func() error {
				// The note goes once the process and all its commands have ended.
				_, err := os.Stat(note)
				opened <- err
				if !opens {
					return errors.New("no new worker")
				}
				return nil
			}})
			result, err := f.service.RestartRequest(t.Context(), RestartInput{RequestID: receipt.RequestID, Model: "gpt-6-luna"})
			if err != nil || (result.WorkerID != "") != opens {
				t.Fatalf("restart = %+v, %v", result, err)
			}
			if err := <-opened; !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the old Copilot's note when the new one opened = %v, want it gone", err)
			}
			if opens {
				f.wait(t, result.RequestID)
				return
			}
			// The old worker keeps its worktree and goes on in its session.
			f.service.backends.Register(worker.Runtime(RuntimeCopilot), f.service.copilotBackend())
			if next := f.submit(t, receipt.WorkerID, "Continue."); next.Status != completed || f.loads(t) != 1 || strings.Contains(lastCopilotPrompt(t, f.log), "New request:") {
				t.Errorf("next request = %s %q with %d loads, want the old session", next.Status, next.Error, f.loads(t))
			}
		})
	}
}

// A stalled session may carry its fault into the follow-up, so it is given up.
func TestCancelOfAStalledCopilotWriterStartsFreshAfterAWIPCommit(t *testing.T) {
	f := newCopilotWriterFixture(t)
	f.service.SetStallLimit(100 * time.Millisecond)
	receipt := f.startWriter(t, copilottest.Step{Run: "echo one > one.txt"})
	f.wait(t, receipt.RequestID)
	stalled, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: copilottest.WaitTask}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	pollCondition(t, func() bool { status, _ := f.service.Status(stalled.RequestID); return status.Stalled != nil })
	if _, err := f.service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, stalled.RequestID); status.Status != canceled || status.WIPCommit == "" {
		t.Errorf("stalled request = %s %q, WIP %q %q", status.Status, status.Error, status.WIPCommit, status.WIPMessage)
	}
	if next := f.submit(t, receipt.WorkerID, "Continue."); next.Status != completed || f.starts(t) != 2 || f.loads(t) != 0 {
		t.Errorf("next request = %s %q with %d starts and %d loads, want a fresh session", next.Status, next.Error, f.starts(t), f.loads(t))
	}
}

// Every check runs before the request is canceled.
func TestCopilotDoesNotTakeOverTheWorktreeOfAnotherRuntime(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, true)
	receipt := f.startWriter(t)
	pollCondition(t, func() bool { return f.backend.runs.Load() == 1 })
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

// Copilot's own turn after a canceled request is not part of the next one.
func TestQueuedRequestAfterACancelIsFreeOfCopilotsOwnTurn(t *testing.T) {
	f := newCopilotWriterFixture(t)
	receipt := f.startWriter(t,
		copilottest.Step{Run: "echo x > started.txt; sleep 0.6", Background: true}, copilottest.Step{Run: "sleep 60"})
	path := filepath.Join(f.worktree(t, receipt.WorkerID).Path, "started.txt")
	pollCondition(t, func() bool { _, err := os.Stat(path); return err == nil })
	if _, err := f.service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	next := f.submit(t, receipt.WorkerID, "Continue.")
	stopped := f.wait(t, receipt.RequestID)
	if next.Status != completed || strings.Contains(next.Reply, copilottest.OwnTurnText) || !strings.HasSuffix(next.Reply, "Answer: Continue.") {
		t.Errorf("next request = %s %q %q", next.Status, next.Error, next.Reply)
	}
	if f.loads(t) != 1 || f.starts(t) != 2 {
		t.Errorf("%d loads in %d processes, want the session restored in a new one", f.loads(t), f.starts(t))
	}
	if stopped.Status != canceled || stopped.Cost == nil || stopped.Cost.Credits == nil || stopped.Cost.Credits.State != worker.CreditsPartial {
		t.Errorf("canceled request = %s, cost %+v; want partial credits", stopped.Status, stopped.Cost)
	}
}

// The cap ends the writer's work: what it did is saved, nobody reviews it, and
// no further request starts Copilot.
func TestCopilotWriterAtItsCreditCapLeavesAWIPCommitAndTakesNoFurtherRequest(t *testing.T) {
	f := newCopilotWriterFixture(t)
	maxCredits := 30
	receipt, err := f.service.Start(StartInput{
		Repository: f.repo, Runtime: RuntimeCopilot, Role: writing, Model: "gpt-6.2-sol", MaxCredits: &maxCredits,
		Task:     copilottest.Steps(copilottest.Step{Run: "echo one > one.txt"}, copilottest.Step{Exhaust: true}),
		Reviewer: ReviewerOptions{Runtime: RuntimeCopilot, Model: "gpt-6.2-sol"},
	})
	if err != nil {
		t.Fatal(err)
	}
	status := f.wait(t, receipt.RequestID)
	if status.Status != failed || !strings.Contains(status.Error, "Session limit reached") || status.WIPCommit == "" {
		t.Fatalf("request = %s %q, WIP %q %q", status.Status, status.Error, status.WIPCommit, status.WIPMessage)
	}
	if got := f.subjects(t, receipt.WorkerID); len(got) != 1 || !strings.HasPrefix(got[0], "WIP: ") {
		t.Errorf("commits = %q, want the WIP commit", got)
	}
	if status.Commits == nil || *status.Commits != 0 || status.Uncommitted == nil || *status.Uncommitted {
		t.Errorf("outcome = %+v, want no commit of the worker and nothing uncommitted", status.RequestWorktreeOutcome)
	}
	if status.Review != nil || len(f.service.Snapshot().Workers) != 1 {
		t.Errorf("review = %+v with %d workers, want none", status.Review, len(f.service.Snapshot().Workers))
	}
	starts := f.starts(t)
	next := f.submit(t, receipt.WorkerID, "Continue.")
	if next.Status != failed || !strings.Contains(next.Error, "higher cap") || f.starts(t) != starts {
		t.Errorf("next request = %s %q after %d further starts, want it refused", next.Status, next.Error, f.starts(t)-starts)
	}
}

// The cleanup of an archived worker runs without a service. A crash can have
// left processes of the worker all the same.
func TestArchivedCleanupWaitsForWhatACrashLeftOfACopilotWriter(t *testing.T) {
	f := newCopilotWriterFixture(t)
	receipt := f.startWriter(t, copilottest.Step{Git: "git commit --allow-empty -m 'feat: nothing'"})
	f.wait(t, receipt.RequestID)
	tree := f.worktree(t, receipt.WorkerID)
	if err := f.service.CloseWorker(t.Context(), receipt.WorkerID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree.Path); err != nil {
		t.Fatalf("the close removed the worktree, so the test shows nothing: %v", err)
	}
	f.stop()
	f.service.WaitForShutdown()
	// Merged work can go with the archive.
	gitFixture(t, f.repo, "merge", "-q", "--ff-only", tree.Branch)

	left := exec.Command("sleep", "60")
	left.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := left.Start(); err != nil {
		t.Fatal(err)
	}
	end := sync.OnceFunc(func() { _ = left.Process.Kill(); _ = left.Wait() })
	defer end()
	started, err := processgroup.LeaderStart(left.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(copilot.Homes(f.stateDir), receipt.WorkerID)
	if err := errors.Join(os.MkdirAll(home, 0o700),
		os.WriteFile(filepath.Join(home, "copilot-process.pid"), fmt.Appendf(nil, "%d %d \n", left.Process.Pid, started), 0o600)); err != nil {
		t.Fatal(err)
	}

	cleanup := NewArchivedCleanup(f.stateDir, receipt.WorkerID)
	remove := func() error {
		preview, err := cleanup.Preview(t.Context())
		if err != nil || preview.Blocked != "" {
			t.Fatalf("preview = %+v, %v", preview, err)
		}
		_, err = cleanup.Remove(t.Context(), preview.Token)
		return err
	}
	if err := remove(); err == nil || !strings.Contains(err.Error(), "previous Copilot CLI process") {
		t.Errorf("removal = %v, want it refused while the process runs", err)
	}
	if _, err := os.Lstat(tree.Path); err != nil {
		t.Fatalf("the worktree is gone: %v", err)
	}
	end()
	if err := remove(); err != nil {
		t.Errorf("removal after the end = %v", err)
	}
}

// A command that outlived the service ends with the next start, also when the
// worker gets no further request.
func TestServiceStartEndsWhatACrashLeftOfACopilotWriter(t *testing.T) {
	f := newCopilotWriterFixture(t)
	receipt := f.startWriter(t, copilottest.Step{Run: "true"})
	f.wait(t, receipt.RequestID)

	// As a Copilot process leaves it: its directory, a command in its sandbox
	// and its note.
	root, err := os.MkdirTemp("/private/tmp", "better-orchestrator-copilot-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700); _ = os.RemoveAll(root) })
	if err := errors.Join(os.Mkdir(root+"/tmp", 0o700), os.Mkdir(root+"/protected", 0o700), os.Chmod(root, 0o500)); err != nil {
		t.Fatal(err)
	}
	left := exec.Command("/usr/bin/sandbox-exec", "-p", `(version 1)(allow default)(deny file-write*)(allow file-write* (subpath "`+root+`/tmp"))`,
		"/bin/sh", "-c", "echo x > "+root+"/tmp/started; exec sleep 60")
	ended := make(chan struct{})
	f.reopen(t, func() {
		// Recreate the ownership evidence written by today's launcher.
		dir := runtimeowner.Directory(f.stateDir, receipt.WorkerID)
		marker := runtimeowner.Marker{Writable: root + "/tmp", Protected: root + "/protected"}
		attempt, err := runtimeowner.BeginWithTemporary(dir, "copilot", &marker, root)
		if err != nil {
			t.Fatal(err)
		}
		leader := exec.Command("/usr/bin/true")
		if err := attempt.Start(leader); err != nil {
			t.Fatal(err)
		}
		if err := leader.Wait(); err != nil {
			t.Fatal(err)
		}
		if err := left.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { _ = left.Wait(); close(ended) }()
		pollCondition(t, func() bool { _, err := os.Stat(root + "/tmp/started"); return err == nil })
		note := filepath.Join(copilot.Homes(f.stateDir), receipt.WorkerID, "copilot-process.pid")
		// A group that is long gone.
		if err := os.WriteFile(note, []byte("99999999 1 "+attempt.ID()+":"+root+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		_ = left.Process.Kill()
		t.Fatal("the command still runs")
	}
	// An ownerless worker has no delivery ack. A closed worker's saved
	// result makes the retired directory eligible for collection.
	if err := f.service.CloseWorker(t.Context(), receipt.WorkerID); err != nil {
		t.Fatal(err)
	}
	pollCondition(t, func() bool { _, err := os.Lstat(root); return errors.Is(err, os.ErrNotExist) })
}
