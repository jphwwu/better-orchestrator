package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type cancelWIPReport struct {
	Commit  string `json:"wip_commit"`
	Message string `json:"wip_message"`
}

func wipReport(t *testing.T, result any) cancelWIPReport {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var report cancelWIPReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestCancelWriterSavesOneWIPCommitAfterTheRuntimeStops(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	before := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	writeWIPFile(t, tree, "tracked.txt", "staged")
	gitFixture(t, tree.Path, "add", "tracked.txt")
	writeWIPFile(t, tree, "tracked.txt", "final")
	writeWIPFile(t, tree, "untracked.txt", "new")
	writeWIPFile(t, tree, ".gitignore", "ignored.txt\n")
	writeWIPFile(t, tree, "ignored.txt", "ignored")

	result, status := cancelWriterAndRelease(t, f, func() {
		if got := gitFixture(t, tree.Path, "rev-parse", "HEAD"); got != before {
			t.Errorf("HEAD changed before the runtime stopped: %s", got)
		}
	})

	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	if head == before || result.Commit != head || status.Commit != head {
		t.Fatalf("cancel = %+v, status = %+v, HEAD = %s (before %s)", result, status, head, before)
	}
	if subject := gitFixture(t, tree.Path, "log", "-1", "--format=%s"); subject != "WIP: draft 'worker' (canceled)" {
		t.Errorf("commit message = %q", subject)
	}
	if parent := gitFixture(t, tree.Path, "rev-parse", "HEAD^"); parent != before {
		t.Errorf("WIP parent = %s, want %s", parent, before)
	}
	if files := gitFixture(t, tree.Path, "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"); files != ".gitignore\ntracked.txt\nuntracked.txt" {
		t.Errorf("WIP files = %q", files)
	}
	if contents := gitFixture(t, tree.Path, "show", "HEAD:tracked.txt"); contents != "final" {
		t.Errorf("committed tracked file = %q, want final contents", contents)
	}
	assertWorktreeOutcome(t, f.recorded(), "0", "false", "")
	if report := wipReport(t, f.recorded()); report.Commit != head {
		t.Errorf("recorded cancellation = %+v, want commit %s", report, head)
	}

	second, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{})
	if err != nil || wipReport(t, second) != (cancelWIPReport{}) || gitFixture(t, tree.Path, "rev-parse", "HEAD") != head {
		t.Errorf("clean cancel = %+v, %v, want no further commit", second, err)
	}
}

func TestCancelWriterLeavesAMergeInProgress(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	mergeHead := filepath.Join(tree.GitDir, "MERGE_HEAD")
	if err := os.WriteFile(mergeHead, []byte(head+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeWIPFile(t, tree, "untracked.txt", "keep me out of the index")

	result, status := cancelWriterAndRelease(t, f, func() {})

	if result.Commit != "" || !strings.Contains(result.Message, "merge was left in progress") || status != result {
		t.Errorf("cancel = %+v, status = %+v, want a message about the merge", result, status)
	}
	if got := gitFixture(t, tree.Path, "rev-parse", "HEAD", "MERGE_HEAD"); got != head+"\n"+head {
		t.Errorf("merge or HEAD changed: %q", got)
	}
	if got := gitFixture(t, tree.Path, "status", "--porcelain"); got != "?? untracked.txt" {
		t.Errorf("worktree status = %q", got)
	}
}

func TestCancelWriterWithCommitNeverKeepsDirtyFiles(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitNever)
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	writeWIPFile(t, tree, "untracked.txt", "partial")

	result, status := cancelWriterAndRelease(t, f, func() {})

	if result != (cancelWIPReport{}) || status != result || gitFixture(t, tree.Path, "rev-parse", "HEAD") != head {
		t.Errorf("cancel = %+v, status = %+v, want no WIP commit", result, status)
	}
	assertWorktreeOutcome(t, f.recorded(), "0", "true", "")
	if got := gitFixture(t, tree.Path, "status", "--porcelain"); got != "?? untracked.txt" {
		t.Errorf("worktree status = %q", got)
	}
}

func TestCancelWriterWithoutChangesMakesNoCommit(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")

	result, status := cancelWriterAndRelease(t, f, func() {})

	if result != (cancelWIPReport{}) || status != result || gitFixture(t, tree.Path, "rev-parse", "HEAD") != head {
		t.Errorf("cancel = %+v, status = %+v, want no WIP commit", result, status)
	}
}

func TestCancelWriterWithNoWIPLeavesTheChangesUncommitted(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	writeWIPFile(t, tree, "untracked.txt", "partial")

	result, status := cancelWriterAndRelease(t, f, func() {}, CancelOptions{NoWIP: true})

	if result != (cancelWIPReport{}) || status != result || gitFixture(t, tree.Path, "rev-parse", "HEAD") != head {
		t.Errorf("cancel = %+v, status = %+v, want no WIP commit", result, status)
	}
	if got := gitFixture(t, tree.Path, "status", "--porcelain"); got != "?? untracked.txt" {
		t.Errorf("worktree status = %q", got)
	}
}

func TestSlowRuntimeStopGetsItsWIPCommitInTheStatus(t *testing.T) {
	previous := cancelWIPWait
	cancelWIPWait = 50 * time.Millisecond
	t.Cleanup(func() { cancelWIPWait = previous })
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	writeWIPFile(t, tree, "untracked.txt", "partial")

	result, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.WIPCommit != "" || !strings.Contains(result.WIPMessage, "still stopping") {
		t.Errorf("cancel = %+v, want a note that the commit follows", result)
	}

	status := f.finish()
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	if got := wipReport(t, status.CoordinatorResult(false)); got.Commit != head || got.Message != "" {
		t.Errorf("status = %+v, want the WIP commit %s", got, head)
	}
}

func TestSaveWIPIsOneStepForEveryCancelPath(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{NoWIP: true}); err != nil {
		t.Fatal(err)
	}
	f.finish()
	snapshot := f.service.Snapshot().Workers[0]
	writeWIPFile(t, tree, "untracked.txt", "partial")

	outcome := f.service.saveWIP(t.Context(), snapshot, "request_saved", wipCanceled)

	if head := gitFixture(t, tree.Path, "rev-parse", "HEAD"); outcome.Commit != head || outcome.Message != "" {
		t.Fatalf("saveWIP = %+v, want the new HEAD %s", outcome, head)
	}
	if again := f.service.saveWIP(t.Context(), snapshot, "request_saved", wipCanceled); again != (wipOutcome{}) {
		t.Errorf("saveWIP on a clean worktree = %+v, want nothing", again)
	}

	snapshot.Commit = worker.CommitNever
	writeWIPFile(t, tree, "other.txt", "partial")
	if never := f.service.saveWIP(t.Context(), snapshot, "request_saved", wipCanceled); never != (wipOutcome{}) || gitFixture(t, tree.Path, "status", "--porcelain") != "?? other.txt" {
		t.Errorf("saveWIP under commit never = %+v", never)
	}
}

func cancelWriterFixture(t *testing.T, mode worker.CommitMode) (*cancelFixture, *Worktree) {
	t.Helper()
	f := startCancelFixtureWithOptions(t, StartInput{Task: "Write code.", Role: writing, Commit: mode, Name: "draft 'worker'"})
	tree := f.service.Snapshot().Workers[0].Worktree
	gitFixture(t, tree.Path, "config", "--local", "user.name", "Fixture")
	gitFixture(t, tree.Path, "config", "user.email", "fixture@example.invalid")
	return f, tree
}

func writeWIPFile(t *testing.T, tree *Worktree, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(tree.Path, name), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func cancelWriterAndRelease(t *testing.T, f *cancelFixture, whileStopping func(), options ...CancelOptions) (cancelWIPReport, cancelWIPReport) {
	t.Helper()
	type outcome struct {
		result CancelResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := f.service.Cancel(f.receipt.WorkerID, append(options, CancelOptions{})[0])
		done <- outcome{result, err}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for f.recorded().Status != canceling {
		if time.Now().After(deadline) {
			t.Fatal("cancel did not reach the runtime")
		}
		time.Sleep(5 * time.Millisecond)
	}
	whileStopping()
	status := f.finish()
	select {
	case outcome := <-done:
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		return wipReport(t, outcome.result), wipReport(t, status.CoordinatorResult(false))
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not return after the runtime stopped")
		return cancelWIPReport{}, cancelWIPReport{}
	}
}

// A WIP commit the Git broker could not record cannot be dissolved later:
// the answer, the status and a restarted worker's note say so instead of
// offering the reset the broker would refuse.
func TestCancelSaysAnUnrecordedWIPCommitCannotBeDissolved(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	writeWIPFile(t, tree, "tracked.txt", "partial")
	// A directory in the record's place makes the record fail.
	if err := os.MkdirAll(filepath.Join(tree.GitDir, "better-orchestrator-wip-commit", "blocked"), 0700); err != nil {
		t.Fatal(err)
	}

	result, status := cancelWriterAndRelease(t, f, func() {})

	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	for _, report := range []cancelWIPReport{result, status} {
		if report.Commit != head || !strings.Contains(report.Message, "cannot dissolve it") {
			t.Fatalf("cancel = %+v, status = %+v, HEAD = %s", result, status, head)
		}
	}
	summary := Request{WIPCommit: result.Commit, WIPMessage: result.Message}.WIPSummary()
	if strings.Contains(summary, "drops it") || !strings.Contains(summary, "cannot dissolve it") {
		t.Fatalf("status line = %q", summary)
	}
	note := restartNote(Worker{Worktree: tree}, RestartResult{WIPCommit: result.Commit, WIPMessage: result.Message})
	if strings.Contains(note, "Dissolve it once") || !strings.Contains(note, "cannot be dissolved") {
		t.Fatalf("restart note = %q", note)
	}
}

func TestWIPSummaryNamesTheCommitOrTheReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		request Request
		want    string
	}{
		{Request{WIPCommit: "0123456789abcdef0123"}, "WIP commit 0123456789ab saved the partial changes. Check the current worktree HEAD before continuing from this commit"},
		{Request{WIPMessage: "a merge was left in progress,\nso nothing was committed"}, "a merge was left in progress, so nothing was committed"},
		{Request{}, ""},
	} {
		if got := tc.request.WIPSummary(); got != tc.want {
			t.Errorf("WIPSummary(%+v) = %q, want %q", tc.request, got, tc.want)
		}
	}
}

func TestCancelBetweenTakingTheRequestAndRunningItSavesWIP(t *testing.T) {
	var service *Service
	afterRequestTaken = func(run *workerRun, request *requestRun) {
		afterRequestTaken = func(*workerRun, *requestRun) {}
		service.mu.Lock()
		tree, id := run.worker.Worktree, run.worker.ID
		service.mu.Unlock()
		gitFixture(t, tree.Path, "config", "--local", "user.name", "Fixture")
		gitFixture(t, tree.Path, "config", "user.email", "fixture@example.invalid")
		writeWIPFile(t, tree, "untracked.txt", "partial")
		go service.Cancel(id, CancelOptions{})
		for !request.isCanceled() {
			time.Sleep(time.Millisecond)
		}
	}
	t.Cleanup(func() { afterRequestTaken = func(*workerRun, *requestRun) {} })

	ctx, cancel := context.WithCancel(t.Context())
	var err error
	service, err = NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})
	service.backends.Register(worker.Runtime(RuntimeOpenCode), slowStopBackend{entered: make(chan struct{}), release: make(chan struct{})})
	receipt, err := service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeOpenCode, Task: "Write code.", Role: writing})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Wait(t.Context(), receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	status, err := service.Status(receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	tree := service.Snapshot().Workers[0].Worktree
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	if got := wipReport(t, status.CoordinatorResult(false)); got.Commit != head || got.Message != "" || status.Status != canceled {
		t.Errorf("status = %s, %+v, want the WIP commit %s", status.Status, got, head)
	}
	if got := gitFixture(t, tree.Path, "status", "--porcelain"); got != "" {
		t.Errorf("worktree status = %q, want clean", got)
	}
}

type unconfirmedTerminalsSession struct{ shutdownSession }

func (unconfirmedTerminalsSession) StopBackgroundTerminals() error {
	return errors.New("the terminals did not answer")
}

func TestCancelWithUnconfirmedBackgroundTerminalsLeavesTheChangesUncommitted(t *testing.T) {
	t.Parallel()
	f := startCancelFixtureWithSession(t, StartInput{Task: "Write code.", Role: writing}, unconfirmedTerminalsSession{})
	tree := f.service.Snapshot().Workers[0].Worktree
	gitFixture(t, tree.Path, "config", "--local", "user.name", "Fixture")
	gitFixture(t, tree.Path, "config", "user.email", "fixture@example.invalid")
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	writeWIPFile(t, tree, "untracked.txt", "partial")

	result, status := cancelWriterAndRelease(t, f, func() {})

	if result.Commit != "" || !strings.Contains(result.Message, "background terminal") || status != result {
		t.Errorf("cancel = %+v, status = %+v, want no commit and the reason", result, status)
	}
	if gitFixture(t, tree.Path, "rev-parse", "HEAD") != head || gitFixture(t, tree.Path, "status", "--porcelain") != "?? untracked.txt" {
		t.Error("the worktree changed")
	}
}

func TestCancelAnswerSaysWhenTheServiceStoppedBeforeTheWIPCommit(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	writeWIPFile(t, tree, "untracked.txt", "partial")
	type outcome struct {
		result CancelResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{})
		done <- outcome{result, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for f.recorded().Status != canceling {
		if time.Now().After(deadline) {
			t.Fatal("cancel did not reach the runtime")
		}
		time.Sleep(5 * time.Millisecond)
	}

	f.shutdown()

	select {
	case got := <-done:
		if got.err != nil || got.result.WIPCommit != "" || !strings.Contains(got.result.WIPMessage, "service stopped before the WIP commit") {
			t.Errorf("cancel = %+v, %v, want a note that the service stopped", got.result, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not return when the service stopped")
	}
}

func TestCancelNamesTheOperationLeftInProgress(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(tree.GitDir, "CHERRY_PICK_HEAD"), []byte(head+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeWIPFile(t, tree, "untracked.txt", "partial")

	result, _ := cancelWriterAndRelease(t, f, func() {})

	if result.Commit != "" || !strings.Contains(result.Message, "cherry-pick was left in progress") {
		t.Errorf("cancel = %+v, want the cherry-pick named", result)
	}
}

func TestWriterOutputSurvivesCancelAndCloseWithoutACommit(t *testing.T) {
	t.Parallel()
	f, tree := cancelWriterFixture(t, worker.CommitAuto)
	writer := onlyWorker(t, f.service)
	writeTestFile(t, tree.Path, ".bo-out/.gitignore", "*\n")
	writeTestFile(t, tree.Path, ".bo-out/fix.patch", "local patch")
	gitFixture(t, tree.Path, "add", "--all")
	if files := gitFixture(t, tree.Path, "status", "--porcelain"); files != "" {
		t.Fatalf("writer output showed up after git add --all: %q", files)
	}

	result, status := cancelWriterAndRelease(t, f, func() {})
	if result != (cancelWIPReport{}) || status != result {
		t.Fatalf("cancel = %+v, status = %+v, want no WIP commit", result, status)
	}

	for range 2 {
		closed, err := f.service.CloseSessionWorkerResult(t.Context(), writer.ID)
		if err != nil {
			t.Fatal(err)
		}
		requireWorktreeKept(t, f.service, writer, closed, ".bo-out")
	}
	preview, err := f.service.PreviewCleanup(writer.ID)
	if err != nil || preview.Token != "" || !strings.Contains(strings.Join(preview.Changes, "\n"), ".bo-out") {
		t.Fatalf("cleanup preview = %+v, %v, want output protected", preview, err)
	}
	data, err := os.ReadFile(filepath.Join(tree.Path, ".bo-out/fix.patch"))
	if err != nil || string(data) != "local patch" {
		t.Fatalf("writer output after close = %q, %v", data, err)
	}
}
