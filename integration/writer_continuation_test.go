package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// The continuation scenarios interrupt a writer with a cancel, a crash or a
// Git conflict and continue it explicitly, on the two runtimes the team
// acceptance names (docs/writer-conformance.md).
var continuationWriters = []string{"codex", "copilot"}

// inspectionLimit is how long after a restart the state of a worktree may take
// to be readable.
const inspectionLimit = 30 * time.Second

// writerInTree completes a first request and checkpoints its worktree.
func (f *writerFixture) writerInTree() (first testReceipt, tree workerCheckout, checkpoint string) {
	f.t.Helper()
	first = f.start(f.h, f.write)
	f.completed(f.h, first)
	tree = f.tree(first.WorkerID)
	return first, tree, f.checkpoint(tree, "Checkpoint")
}

// holdTurn submits a held turn and waits for its partial reply.
func (f *writerFixture) holdTurn(workerID string) testReceipt {
	f.t.Helper()
	held := f.submit(f.h, workerID, f.hold)
	f.holdPartial(held)
	return held
}

// leavePartialWork changes a tracked file, adds an untracked one and stages a
// new one.
func (f *writerFixture) leavePartialWork(tree workerCheckout) {
	f.t.Helper()
	writeTestFile(f.t, filepath.Join(tree.Path, "shared.txt"), "changed")
	writeTestFile(f.t, filepath.Join(tree.Path, "staged.txt"), "staged")
	gitInCheckout(f.h, tree.Path, "add", "staged.txt")
	writeTestFile(f.t, filepath.Join(tree.Path, "untracked.txt"), "untracked")
}

func (f *writerFixture) requireContents(tree workerCheckout) {
	f.t.Helper()
	for name, want := range map[string]string{"shared.txt": "changed", "staged.txt": "staged", "untracked.txt": "untracked"} {
		if got := readFile(f.t, filepath.Join(tree.Path, name)); got != want {
			f.t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
}

// requireUncommitted checks that the partial work is still where it was left,
// on the commit the writer stood on.
func (f *writerFixture) requireUncommitted(tree workerCheckout, head string) {
	f.t.Helper()
	f.requireCheckout(tree, head, "M shared.txt\nA  staged.txt\n?? untracked.txt")
}

// requireDissolved checks that the partial work is staged again on the commit
// below the WIP commit.
func (f *writerFixture) requireDissolved(tree workerCheckout, head string) {
	f.t.Helper()
	f.requireCheckout(tree, head, "M  shared.txt\nA  staged.txt\nA  untracked.txt")
}

func (f *writerFixture) requireCheckout(tree workerCheckout, head, status string) {
	f.t.Helper()
	if got := gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD"); got != head {
		f.t.Fatalf("HEAD = %s, want %s", got, head)
	}
	if got := gitInCheckout(f.h, tree.Path, "status", "--porcelain"); got != status {
		f.t.Fatalf("status = %q, want %q", got, status)
	}
	f.requireContents(tree)
}

// recovery is what status reports about the request's worktree, read by h.
func (f *writerFixture) recovery(h *harness, request testReceipt) (core.CoordinatorRequest, *core.WorktreeRecovery) {
	f.t.Helper()
	status := cliJSON[core.CoordinatorRequest](h, "status", request.RequestID)
	if status.WorktreeRecovery == nil {
		f.t.Fatalf("no recovery evidence: %+v", status)
	}
	return status, status.WorktreeRecovery
}

// restarted starts the service again and returns a harness whose reads fail
// once the state took longer than inspectionLimit to be readable.
func (f *writerFixture) restarted() *harness {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.h.context, inspectionLimit)
	f.t.Cleanup(cancel)
	f.h.startService()
	inspection := *f.h
	inspection.context = ctx
	return &inspection
}

// TestWriterContinuationAfterACancel: a cancel saves a changed, a staged and an
// untracked file in one WIP commit. The writer dissolves it once through the
// Git broker, which stages the same changes again, and a second attempt changes
// nothing.
func TestWriterContinuationAfterACancel(t *testing.T) {
	forWriters(t, continuationWriters, func(t *testing.T, f *writerFixture) {
		first, tree, checkpoint := f.writerInTree()
		held := f.holdTurn(first.WorkerID)
		f.leavePartialWork(tree)

		canceled := cliJSON[cancelReceipt](f.h, "cancel", first.WorkerID)
		cliJSON[testRequest](f.h, "wait", held.RequestID)
		status, r := f.recovery(f.h, held)
		if status.Status != "canceled" || canceled.WIP == "" || r.WIPCommit != canceled.WIP || r.Head != canceled.WIP ||
			r.WIPState != "at_head" || r.WIPEvidence != "verified" || r.Branch != tree.Branch || r.Path != tree.Path ||
			r.NextAction != "Inspect the saved WIP commit and its changes before continuing." {
			t.Fatalf("canceled status %s, recovery %+v", status.Status, r)
		}
		f.requireContents(tree)
		if files := gitInCheckout(f.h, tree.Path, "diff", "--name-only", checkpoint, "HEAD"); files != "shared.txt\nstaged.txt\nuntracked.txt" {
			t.Fatalf("files of the WIP commit = %q", files)
		}

		dissolve := f.run("git reset --soft HEAD~1")
		f.completed(f.h, f.submit(f.h, first.WorkerID, dissolve))
		f.requireDissolved(tree, checkpoint)
		if _, r := f.recovery(f.h, held); r.WIPEvidence != "consumed" || r.WIPState != "not_at_head" {
			t.Fatalf("evidence after the continuation: %+v", r)
		}

		// A repeated continuation finds no WIP commit and changes nothing.
		f.completed(f.h, f.submit(f.h, first.WorkerID, dissolve))
		f.requireDissolved(tree, checkpoint)
		f.requirePrompts(f.write, f.hold, dissolve, dissolve)
	})
}

// TestWriterContinuationAfterACrashBeforeTheWIPIsRecorded: a crash ends the WIP
// step after it moved the branch and before it recorded the commit. After the
// restart the status names the commit and its reset, and the continuation
// gives back the changes once.
func TestWriterContinuationAfterACrashBeforeTheWIPIsRecorded(t *testing.T) {
	forWriters(t, continuationWriters, func(t *testing.T, f *writerFixture) {
		first, tree, checkpoint := f.writerInTree()
		held := f.holdTurn(first.WorkerID)
		f.leavePartialWork(tree)
		f.waitDurable(held.RequestID, f.partial)
		pids := f.pids(first.WorkerID)

		// A pipe in the place of the record's staging file holds the broker
		// after the branch moved. The cancel's answer is lost in the crash.
		gate := filepath.Join(tree.GitDir, wipRecordStagingFile)
		if err := syscall.Mkfifo(gate, 0o600); err != nil {
			t.Fatal(err)
		}
		cancel := f.h.command("cancel", first.WorkerID)
		if err := cancel.Start(); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, func() bool { return gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD") != checkpoint })
		f.h.crash()
		_ = cancel.Wait()
		if err := os.Remove(gate); err != nil {
			t.Fatal(err)
		}
		wip := gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD")

		inspection := f.restarted()
		var r *core.WorktreeRecovery
		pollUntilContext(t, inspection.context, func() bool {
			_, r = f.recovery(inspection, held)
			return r.WIPEvidence == "verified" && r.Hold == "" && r.GitOperation == ""
		})
		f.requireEnded(pids)
		reset := "git reset --soft " + wip + "~1"
		if r.WIPCommit != wip || r.Head != wip || r.WIPState != "at_head" || !strings.Contains(r.NextAction, reset) {
			t.Fatalf("recovered evidence: %+v", r)
		}

		dissolve := f.run(reset)
		f.completed(f.h, f.submit(f.h, first.WorkerID, dissolve))
		f.requireDissolved(tree, checkpoint)
		if _, r := f.recovery(f.h, held); r.WIPEvidence != "consumed" || strings.Contains(r.NextAction, "git reset") {
			t.Fatalf("evidence after the continuation: %+v", r)
		}
		f.completed(f.h, f.submit(f.h, first.WorkerID, dissolve))
		f.requireDissolved(tree, checkpoint)
		f.requirePrompts(f.write, f.hold, dissolve, dissolve)
	})
}

// gitAddRuns reports that the Git process the broker recorded for its running
// step is its git add.
func gitAddRuns(gitDir string) bool {
	data, err := os.ReadFile(filepath.Join(gitDir, "better-orchestrator-git", "process.json"))
	var recorded struct{ Group int }
	if err != nil || json.Unmarshal(data, &recorded) != nil || recorded.Group <= 1 {
		return false
	}
	output, _ := exec.Command("ps", "-o", "command=", "-g", strconv.Itoa(recorded.Group)).Output()
	return strings.Contains(string(output), " add --all")
}

// holdGitAdd makes every git add of the repository wait, as on a slow disk,
// until the returned release.
func (f *writerFixture) holdGitAdd() (release func()) {
	f.t.Helper()
	// The broker's sandbox allows the path as written, so it must hold no link.
	directory, err := filepath.EvalSymlinks(f.t.TempDir())
	if err != nil {
		f.t.Fatal(err)
	}
	pipe := filepath.Join(directory, "excludes")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		f.t.Fatal(err)
	}
	gitInCheckout(f.h, f.h.repo, "config", "core.excludesFile", pipe)
	release = sync.OnceFunc(func() {
		// No later Git opens the pipe; the waiting one gets an empty file.
		gitInCheckout(f.h, f.h.repo, "config", "--unset", "core.excludesFile")
		if writer, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = writer.Close()
		}
	})
	f.t.Cleanup(release)
	return release
}

// TestWriterContinuationAfterACrashDuringAGitStep: a crash leaves the Git
// process of the WIP step running. The restarted service shows the unfinished
// step and keeps the worktree from every new request while that process runs.
// Afterwards nothing was committed, and only an explicit request runs.
func TestWriterContinuationAfterACrashDuringAGitStep(t *testing.T) {
	forWriters(t, continuationWriters, func(t *testing.T, f *writerFixture) {
		first, tree, checkpoint := f.writerInTree()
		held := f.holdTurn(first.WorkerID)
		f.leavePartialWork(tree)
		f.waitDurable(held.RequestID, f.partial)
		pids := f.pids(first.WorkerID)

		release := f.holdGitAdd()
		cancel := f.h.command("cancel", first.WorkerID)
		if err := cancel.Start(); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, func() bool { return gitAddRuns(tree.GitDir) })
		f.h.crash()
		_ = cancel.Wait()

		inspection := f.restarted()
		status, r := f.recovery(inspection, held)
		if status.Status != "interrupted" || r.GitOperation != "Git broker WIP creation is pending or interrupted" ||
			r.Path != tree.Path || r.Branch != tree.Branch || r.Head != checkpoint || r.WIPCommit != "" ||
			r.NextAction != "Inspect the worktree and establish that the earlier process or Git step is settled. Refresh the evidence afterwards." {
			t.Fatalf("status %s, recovery %+v", status.Status, r)
		}
		f.requireEnded(pids)
		refused := f.submit(f.h, first.WorkerID, writerFollow)
		if result := cliJSON[testRequest](f.h, "wait", refused.RequestID); result.Status != "failed" ||
			!strings.Contains(result.Error, "may still change its worktree") {
			t.Fatalf("request while Git still runs = %+v, want it refused", result)
		}

		release()
		retry := f.submit(f.h, first.WorkerID, writerRetry)
		f.completed(f.h, retry)
		if _, r := f.recovery(f.h, held); r.GitOperation != "" || r.Hold != "" || r.WIPCommit != "" {
			t.Fatalf("recovery after Git ended: %+v", r)
		}
		f.requireUncommitted(tree, checkpoint)
		// The refused request never reached the runtime.
		f.requirePrompts(f.write, f.hold, writerRetry)
	})
}

// leaveMergeConflict merges a base that changed the same line, through the Git
// broker as for a worker, and returns the worktree's commit and the base's.
func (f *writerFixture) leaveMergeConflict(tree workerCheckout) (ours, theirs string) {
	f.t.Helper()
	writeTestFile(f.t, filepath.Join(tree.Path, "shared.txt"), "worker")
	ours = f.checkpoint(tree, "Worker change")
	branch := gitInCheckout(f.h, f.h.repo, "branch", "--show-current")
	writeTestFile(f.t, filepath.Join(f.h.repo, "shared.txt"), "base")
	gitInCheckout(f.h, f.h.repo, "commit", "-am", "Base change")
	theirs = gitInCheckout(f.h, f.h.repo, "rev-parse", "HEAD")
	metadata, err := sandbox.WorktreeMetadata(tree.Path, tree.CommonDir, tree.GitDir, tree.Branch)
	if err != nil {
		f.t.Fatal(err)
	}
	metadata.MergeBase = "refs/heads/" + branch
	result, err := sandbox.RunGit(f.h.context, "git merge "+branch, tree.Path, metadata)
	if err != nil || result.ExitCode != 1 {
		f.t.Fatalf("the fixture merge = %+v, %v, want a conflict", result, err)
	}
	return ours, theirs
}

// requireConflict checks that nobody completed or aborted the merge.
func (f *writerFixture) requireConflict(tree workerCheckout, ours, theirs string) {
	f.t.Helper()
	if head := gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD"); head != ours {
		f.t.Fatalf("HEAD = %s, want %s", head, ours)
	}
	if merging := gitInCheckout(f.h, tree.Path, "rev-parse", "MERGE_HEAD"); merging != theirs {
		f.t.Fatalf("MERGE_HEAD = %s, want %s", merging, theirs)
	}
	contents := readFile(f.t, filepath.Join(tree.Path, "shared.txt"))
	if unmerged := gitInCheckout(f.h, tree.Path, "ls-files", "--unmerged"); unmerged == "" ||
		!strings.Contains(contents, "<<<<<<<") || !strings.Contains(contents, "worker") || !strings.Contains(contents, "base") {
		f.t.Fatalf("the conflict is gone: unmerged %q, shared.txt %q", unmerged, contents)
	}
}

// continueMergeConflict leaves a conflict, stops the writer with a cancel and
// with a crash, and continues it. The interrupted turns run in the service of
// the older build, when there is one, and this build recovers them.
func continueMergeConflict(t *testing.T, f *writerFixture, older string) {
	if older != "" {
		shutDown(f.h)
		current := f.h.binary
		f.h.binary = older
		f.h.startService()
		// Every start after the crash runs this build.
		defer func() { f.h.binary = current }()
		f.interruptedMergeConflict(current)
		return
	}
	f.interruptedMergeConflict(f.h.binary)
}

func (f *writerFixture) interruptedMergeConflict(current string) {
	t := f.t
	first, tree, _ := f.writerInTree()
	ours, theirs := f.leaveMergeConflict(tree)

	held := f.holdTurn(first.WorkerID)
	canceled := cliJSON[cancelReceipt](f.h, "cancel", first.WorkerID)
	cliJSON[testRequest](f.h, "wait", held.RequestID)
	if canceled.WIP != "" || !strings.Contains(canceled.Message, "a merge was left in progress") {
		t.Fatalf("cancel during a conflict = %+v", canceled)
	}
	f.requireConflict(tree, ours, theirs)

	crashed := f.holdTurn(first.WorkerID)
	f.waitDurable(crashed.RequestID, f.partial)
	pids := f.pids(first.WorkerID)
	f.h.crash()
	f.h.binary = current
	inspection := f.restarted()
	f.requireEnded(pids)
	f.requireConflict(tree, ours, theirs)

	// Readers that come at once, and one after a further restart, see the same
	// state, and reading confirms no delivery.
	requireUnfinishedMerge := func(h *harness, request testReceipt, want string) {
		t.Helper()
		status, r := f.recovery(h, request)
		if status.Status != want || r.GitOperation != "Git merge is unfinished" || r.Head != ours || r.Branch != tree.Branch ||
			r.Path != tree.Path || r.WIPCommit != "" || r.WIPMessage == "" || r.NextAction == "" {
			t.Fatalf("status %s, recovery %+v", status.Status, r)
		}
	}
	var readers sync.WaitGroup
	changes := make(chan core.RequestChanges, 2)
	statuses := make(chan core.CoordinatorRequest, 2)
	for range 2 {
		readers.Go(func() { changes <- cliJSON[core.RequestChanges](inspection, "changes", crashed.RequestID) })
		readers.Go(func() {
			statuses <- cliJSON[core.CoordinatorRequest](inspection, "status", crashed.RequestID)
		})
	}
	readers.Wait()
	close(changes)
	close(statuses)
	for c := range changes {
		if c.Acceptance.Ready || c.Worktree.Recovery == nil || c.Worktree.Recovery.GitOperation != "Git merge is unfinished" {
			t.Fatalf("changes during a conflict: %+v", c)
		}
	}
	for s := range statuses {
		if s.WorktreeRecovery == nil || s.WorktreeRecovery.GitOperation != "Git merge is unfinished" || s.WorktreeRecovery.Head != ours {
			t.Fatalf("status during a conflict: %+v", s)
		}
	}
	requireUnfinishedMerge(inspection, held, "canceled")
	requireUnfinishedMerge(inspection, crashed, "interrupted")
	shutDown(f.h)
	requireUnfinishedMerge(f.restarted(), crashed, "interrupted")
	f.requireConflict(tree, ours, theirs)

	resolve := f.run("printf resolved > shared.txt", "git add shared.txt", "git commit -m 'Resolve the conflict'")
	f.completed(f.h, f.submit(f.h, first.WorkerID, resolve))
	if parents := gitInCheckout(f.h, tree.Path, "rev-list", "--parents", "-n", "1", "HEAD"); !slices.Equal(strings.Fields(parents)[1:], []string{ours, theirs}) {
		t.Fatalf("parents = %s, want one merge commit of %s and %s", parents, ours, theirs)
	}
	if status := gitInCheckout(f.h, tree.Path, "status", "--porcelain"); status != "" || readFile(t, filepath.Join(tree.Path, "shared.txt")) != "resolved" {
		t.Fatalf("after the continuation: status %q", status)
	}
	if _, r := f.recovery(f.h, crashed); r.GitOperation != "" {
		t.Fatalf("recovery after the resolution: %+v", r)
	}
	f.requirePrompts(f.write, f.hold, f.hold, resolve)
}

// TestWriterContinuationOfAMergeConflict: a cancel and a crash leave a conflict
// exactly as it was, and an explicit request resolves it into one merge commit.
func TestWriterContinuationOfAMergeConflict(t *testing.T) {
	forWriters(t, continuationWriters, func(t *testing.T, f *writerFixture) {
		continueMergeConflict(t, f, "")
	})
}

// TestWriterContinuationOfAnOlderServicesMergeConflict: the same, with the
// canceled and crashed turns run by an older build and recovered by this one.
func TestWriterContinuationOfAnOlderServicesMergeConflict(t *testing.T) {
	older, err := buildDeliveryRevision("pre-wip-owner", preWIPOwnerCommit)
	if err != nil {
		if strings.Contains(err.Error(), "git archive") {
			t.Skipf("the checkout lacks the older build: %v", err)
		}
		t.Fatal(err)
	}
	forWriters(t, continuationWriters, func(t *testing.T, f *writerFixture) {
		continueMergeConflict(t, f, older)
	})
}

// TestWriterContinuationPassesTheInterruptedCheck: a crash ends the service
// while a writer's check runs. An explicit request runs the same check, which
// passes.
func TestWriterContinuationPassesTheInterruptedCheck(t *testing.T) {
	forWriters(t, continuationWriters, func(t *testing.T, f *writerFixture) {
		// The check waits in the worktree until the test releases it.
		writeTestFile(t, filepath.Join(f.h.repo, ".gitignore"), ".check-running\n.check-release\n")
		writeTestFile(t, filepath.Join(f.h.repo, "check.sh"),
			"echo $$ > .check-running\nwhile [ ! -e .check-release ]; do sleep 0.05; done\ngrep -qx write "+writerActions+"\n")
		gitInCheckout(f.h, f.h.repo, "add", ".gitignore", "check.sh")
		gitInCheckout(f.h, f.h.repo, "commit", "-m", "Add the check")

		args := []string{"start", "--repo", f.h.repo, "--role", "writing", "--task", f.write, "--check", "sh check.sh"}
		first := cliJSON[testReceipt](f.h, append(args, f.startArgs...)...)
		tree := waitForWritingCheckout(f.h, first.WorkerID)
		running := filepath.Join(tree.Path, ".check-running")
		pollUntil(t, func() bool {
			data, err := os.ReadFile(running)
			return err == nil && strings.TrimSpace(string(data)) != ""
		})
		check := writerProcess{recorded: true}
		var err error
		if check.pid, err = strconv.Atoi(strings.TrimSpace(readFile(t, running))); err != nil {
			t.Fatal(err)
		}

		started, err := processgroup.LeaderStart(check.pid)
		if err != nil || started == 0 {
			t.Fatalf("identify the check's process %d: %v", check.pid, err)
		}
		check.started = started
		f.owned = append(f.owned, check)

		f.h.crash()
		inspection := f.restarted()
		status, r := f.recovery(inspection, first)
		if status.Status != "interrupted" || status.Check == nil || status.Check.Status != "interrupted" ||
			r.Path != tree.Path || r.Branch != tree.Branch || r.NextAction == "" {
			t.Fatalf("status %s, check %+v, recovery %+v", status.Status, status.Check, r)
		}
		// The crashed service's check could still change the worktree: the
		// restarted service ends it without a new request.
		f.requireGone([]writerProcess{check})

		writeTestFile(t, filepath.Join(tree.Path, ".check-release"), "")
		follow := f.submit(f.h, first.WorkerID, writerFollow)
		f.completed(f.h, follow)
		passed := cliJSON[core.CoordinatorRequest](f.h, "status", follow.RequestID)
		if passed.Check == nil || passed.Check.Status != "passed" {
			t.Fatalf("check of the continuation: %+v", passed.Check)
		}
	})
}
