package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
)

// The writer conformance matrix runs the same critical flows against every
// writing runtime through the compiled service and its CLI, in a real Git
// repository, with only deterministic fake CLIs or a local model server. The
// matrix and its rationale are in docs/writer-conformance.md.
//
// Each fixture reports what its runtime really received: the prompts (one per
// turn that reached the runtime) and the actions its write task ran (one line
// in .fixture-actions of the worktree). The scenarios compare them with what
// the flow allows, so a prompt or action that a recovery repeats shows.
const (
	writerWrite       = "Conformance: write the file."
	writerFollow      = "Conformance: follow up."
	writerRetry       = "Conformance: retry the interrupted work."
	writerPartial     = "Conformance partial."
	writerActions     = ".fixture-actions"
	writerGate        = ".fixture-gate"
	claudeGateReached = ".fixture-claude-gate-reached"
	// writerApproval asks for an approval where the runtime can; claudeHold
	// and codexHold hold a turn.
	writerApproval = "Conformance: ask for approval."
	claudeHold     = "Conformance: hold the turn (Claude Code)."
	codexHold      = "Conformance: hold the turn (Codex)."
	// codexCommands precedes the JSON list of commands of a Codex task.
	codexCommands = "Conformance: run these commands. "
)

// writerFixture is one runtime of the matrix.
type writerFixture struct {
	t         *testing.T
	h         *harness
	runtime   string
	startArgs []string
	// write runs one action in the worktree and completes; hold streams
	// partial output and then holds its turn until it is canceled or the
	// service ends.
	write, hold string
	// run is the task that runs the given commands in the worktree, those
	// that start with git through the service's Git broker. It is nil for a
	// runtime whose fixture cannot run them.
	run func(commands ...string) string
	// partial is the output the hold task streams before it holds.
	partial string
	// prompts are the tasks the runtime received, as the task text it saw.
	prompts func() []string
	// processes are the runtime processes started for a worker (for the check
	// that a crash or a cancel leaves none); nil when the fixture cannot name
	// them.
	processes func(workerID string) []int
	// processBirths maps fixture-reported PIDs to their birth time when the
	// runtime runs outside its worktree (OpenCode).
	processBirths func(workerID string) map[int]int64
	// cancelEnds reports that a cancel ends the worker's runtime process:
	// Claude Code runs one process per turn, and Copilot CLI's process is
	// ended by the service (ADR 0015); OpenCode answers the cancel and keeps
	// its process and session.
	cancelEnds bool
	// heldEnded reports that the runtime's held turn ended on its side; used
	// where the fixture has no process of its own to name.
	heldEnded func() bool
	// gate withholds (true) or releases (false) the runtime: no process takes
	// a prompt while it is on.
	gate func(bool)
	// rollsBack reports that the runtime opens its session while the worker
	// starts (worker.Backend.PreparesAtStart), so a service end during that
	// startup ends the start, and the checkout is rolled back. The others
	// open it with the first turn and keep the worker.
	rollsBack bool
	// atGate reports that the runtime of a worker has reached the gate where
	// that is observable (Copilot's process starts before it stalls); nil
	// when the worktree itself is the barrier.
	atGate func(workerID string) bool
	// prepare runs once the repository exists, before the first worker.
	prepare func()
	// owned are the runtime processes this fixture's logs named; the cleanup
	// ends those still alive, so a failed test leaves none behind.
	owned []writerProcess
	// approval is the task that asks for an approval, and effect the file its
	// action would create; empty when the fixture cannot ask.
	approval, effect string
}

// writerRuntimes lists the matrix rows. A runtime that its host cannot run
// skips with its reason.
var writerRuntimes = []struct {
	name string
	open func(*testing.T) *writerFixture
}{
	{"codex", openCodexWriter},
	{"claude-code", openClaudeCodeWriter},
	{"opencode", openOpenCodeWriter},
	{"copilot", openCopilotWriter},
}

func forEachWriter(t *testing.T, scenario func(*testing.T, *writerFixture)) {
	forWriters(t, []string{"codex", "claude-code", "opencode", "copilot"}, scenario)
}

func forWriters(t *testing.T, names []string, scenario func(*testing.T, *writerFixture)) {
	for _, row := range writerRuntimes {
		if !slices.Contains(names, row.name) {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			f := row.open(t)
			f.t = t
			f.h.t = t
			commitInitialFile(f.h)
			gitInCheckout(f.h, f.h.repo, "config", "user.name", "Fixture")
			gitInCheckout(f.h, f.h.repo, "config", "user.email", "fixture@example.invalid")
			if f.prepare != nil {
				f.prepare()
			}
			t.Cleanup(f.cleanupProcesses)
			scenario(t, f)
		})
	}
}

// start starts a writing worker of the runtime on a task, as the given
// conversation (the harness itself when h is nil).
func (f *writerFixture) start(h *harness, task string) testReceipt {
	f.t.Helper()
	args := []string{"start", "--repo", f.h.repo, "--role", "writing", "--task", task}
	return cliJSON[testReceipt](h, append(args, f.startArgs...)...)
}

func (f *writerFixture) submit(h *harness, workerID, task string) testReceipt {
	f.t.Helper()
	return cliJSON[testReceipt](h, "submit", "--worker", workerID, "--task", task)
}

func (f *writerFixture) completed(h *harness, receipt testReceipt) testRequest {
	f.t.Helper()
	result := cliJSON[testRequest](h, "wait", receipt.RequestID)
	if result.Status != "completed" {
		f.t.Fatalf("request %s = %+v, want completed", receipt.RequestID, result)
	}
	return result
}

// holdPartial waits until the request shows the partial output of the held turn.
func (f *writerFixture) holdPartial(receipt testReceipt) {
	f.t.Helper()
	pollUntil(f.t, func() bool {
		return strings.Contains(cliJSON[testRequest](f.h, "status", receipt.RequestID).Reply, f.partial)
	})
}

func (f *writerFixture) tree(workerID string) workerCheckout {
	f.t.Helper()
	return findWritingCheckout(f.t, cliJSON[listedWorktrees](f.h, "list"), workerID)
}

// checkpoint commits what the worker wrote, as a runtime's own commit would.
func (f *writerFixture) checkpoint(tree workerCheckout, message string) string {
	f.t.Helper()
	gitInCheckout(f.h, tree.Path, "add", "-A")
	gitInCheckout(f.h, tree.Path, "commit", "-m", message)
	return gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD")
}

// sameCheckout compares what identifies a checkout; a restart marks it restored.
func sameCheckout(a, b workerCheckout) bool {
	return a.Path == b.Path && a.Branch == b.Branch && a.BaseCommit == b.BaseCommit
}

// actionCount is the number of actions the runtime ran in the worktree.
func (f *writerFixture) actionCount(tree workerCheckout) int {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(tree.Path, writerActions))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.Count(string(data), "write")
}

// requirePrompts fails unless the runtimes received exactly these tasks, in
// any order (workers run in parallel). A received text matches a task when it
// contains it: a runtime may add a charter or excerpts around it.
func (f *writerFixture) requirePrompts(want ...string) {
	f.t.Helper()
	got := f.prompts()
	var seen []string
	for _, text := range got {
		// The task a prompt carries is the one that appears last in it: a
		// runtime may put a charter or excerpts of earlier requests before it.
		match, at := text, -1
		for _, task := range append([]string{f.write, f.hold, writerFollow, writerRetry, f.approval}, want...) {
			if index := strings.LastIndex(text, task); task != "" && index > at {
				match, at = task, index
			}
		}
		seen = append(seen, match)
	}
	want = slices.Clone(want)
	slices.Sort(seen)
	slices.Sort(want)
	if !slices.Equal(seen, want) {
		f.t.Fatalf("the runtime received %q, want exactly %q", got, want)
	}
}

// writerProcess identifies an observed fixture process across a PID reuse.
type writerProcess struct {
	pid      int
	started  int64
	recorded bool
}

// requireGone waits for the same process, rather than a PID that may now
// identify a different process belonging to the user.
func (f *writerFixture) requireGone(processes []writerProcess) {
	f.t.Helper()
	for _, process := range processes {
		pollUntil(f.t, func() bool {
			started, err := processgroup.LeaderStart(process.pid)
			return err == nil && started != process.started
		})
	}
}

// usesFixtureWorktree checks the working directory before treating a PID from
// a fixture's prompt log as a process the test may signal.
func (f *writerFixture) usesFixtureWorktree(pid int) (bool, error) {
	root, err := filepath.EvalSymlinks(filepath.Join(f.h.stateDir, "worktrees"))
	if err != nil {
		return false, err
	}
	root += string(filepath.Separator)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "lsof", "-b", "-n", "-P", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn").Output()
	for line := range strings.SplitSeq(string(output), "\n") {
		if strings.HasPrefix(line, "n"+root) {
			return true, nil
		}
	}
	return false, err
}

func (f *writerFixture) cleanupProcesses() {
	for _, process := range f.owned {
		if !process.recorded {
			owned, err := f.usesFixtureWorktree(process.pid)
			if err != nil || !owned {
				continue
			}
		}
		started, err := processgroup.LeaderStart(process.pid)
		if err == nil && started == process.started {
			_ = syscall.Kill(process.pid, syscall.SIGKILL)
		}
	}
}

func (f *writerFixture) workerRequests(workerID string) []string {
	f.t.Helper()
	for _, worker := range cliJSON[struct {
		Workers []struct {
			ID  string   `json:"id"`
			IDs []string `json:"request_ids"`
		}
	}](f.h, "list").Workers {
		if worker.ID == workerID {
			return worker.IDs
		}
	}
	f.t.Fatalf("worker %s is not listed", workerID)
	return nil
}

// TestWriterConformanceFollowUp: a start and a successful follow-up run one
// prompt each and one action, the worktree and its commit stay, and a second
// worker of the runtime is independent.
func TestWriterConformanceFollowUp(t *testing.T) {
	forEachWriter(t, func(t *testing.T, f *writerFixture) {
		first := f.start(f.h, f.write)
		f.completed(f.h, first)
		tree := f.tree(first.WorkerID)
		checkpoint := f.checkpoint(tree, "Checkpoint")

		other := f.start(f.h, f.write)
		f.completed(f.h, other)
		followUp := f.submit(f.h, first.WorkerID, writerFollow)
		f.completed(f.h, followUp)

		if f.tree(first.WorkerID) != tree || gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD") != checkpoint {
			t.Errorf("the follow-up changed the worktree or its commit")
		}
		if got := f.actionCount(tree); got != 1 {
			t.Errorf("actions of the first worker = %d, want 1", got)
		}
		if got := f.actionCount(f.tree(other.WorkerID)); got != 1 {
			t.Errorf("actions of the second worker = %d, want 1", got)
		}
		f.requirePrompts(f.write, f.write, writerFollow)
	})
}

// TestWriterConformanceCancelDuringATurn: a cancel while a turn holds keeps the
// partial reply, the checkpoint commit and the files, commits the rest as a
// WIP commit, leaves another worker alone and lets a follow-up run.
func TestWriterConformanceCancelDuringATurn(t *testing.T) {
	forEachWriter(t, func(t *testing.T, f *writerFixture) {
		first := f.start(f.h, f.write)
		f.completed(f.h, first)
		other := f.start(f.h, f.write)
		f.completed(f.h, other)
		tree := f.tree(first.WorkerID)
		checkpoint := f.checkpoint(tree, "Checkpoint")

		held := f.submit(f.h, first.WorkerID, f.hold)
		f.holdPartial(held)
		if err := os.WriteFile(filepath.Join(tree.Path, "wip.txt"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		pids := f.pids(first.WorkerID)
		if f.processes != nil && len(pids) == 0 {
			t.Fatal("the fixture held a turn but reported no live owned process")
		}
		result := cliJSON[cancelReceipt](f.h, "cancel", first.WorkerID)
		status := cliJSON[testRequest](f.h, "wait", held.RequestID)
		if status.Status != "canceled" || !strings.Contains(status.Reply, f.partial) || !slices.Equal(result.Requests, []string{held.RequestID}) {
			t.Fatalf("canceled request = %+v, cancel %+v", status, result)
		}
		head := gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD")
		if result.WIP == "" || result.WIP != head || gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD~1") != checkpoint {
			t.Errorf("WIP commit %q, HEAD %s: want one commit on the checkpoint %s", result.WIP, head, checkpoint)
		}
		if readFile(t, filepath.Join(tree.Path, "wip.txt")) != "partial" || f.actionCount(tree) != 1 {
			t.Errorf("the cancel lost files or repeated an action")
		}
		f.requirePrompts(f.write, f.write, f.hold)
		if f.cancelEnds {
			f.requireGone(pids)
		}
		if f.heldEnded != nil {
			pollUntil(t, f.heldEnded)
		}

		// The other worker never noticed, and the canceled one continues.
		f.completed(f.h, f.submit(f.h, other.WorkerID, writerFollow))
		f.completed(f.h, f.submit(f.h, first.WorkerID, writerFollow))
		f.requirePrompts(f.write, f.write, f.hold, writerFollow, writerFollow)
		if f.actionCount(tree) != 1 || f.actionCount(f.tree(other.WorkerID)) != 1 {
			t.Errorf("a follow-up repeated an action")
		}
	})
}

// TestWriterConformanceCrashAfterThePromptWasAccepted: a hard end of the
// service while a turn holds ends the request as interrupted with its partial
// reply, keeps IDs, the commit and the files, leaves no runtime process,
// starts no work again by itself and runs an explicit retry once.
func TestWriterConformanceCrashAfterThePromptWasAccepted(t *testing.T) {
	forEachWriter(t, func(t *testing.T, f *writerFixture) {
		first := f.start(f.h, f.write)
		f.completed(f.h, first)
		other := f.start(f.h, f.write)
		f.completed(f.h, other)
		tree := f.tree(first.WorkerID)
		checkpoint := f.checkpoint(tree, "Checkpoint")
		previous := f.submit(f.h, first.WorkerID, f.hold)
		f.holdPartial(previous)
		writeTestFile(t, filepath.Join(tree.Path, "earlier.txt"), "saved by the earlier request")
		saved := cliJSON[cancelReceipt](f.h, "cancel", first.WorkerID)
		if saved.WIP == "" || gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD") != saved.WIP ||
			gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD~1") != checkpoint {
			t.Fatalf("previous cancel must leave a WIP commit above the checkpoint: %+v", saved)
		}
		held := f.submit(f.h, first.WorkerID, f.hold)
		f.holdPartial(held)
		if err := os.WriteFile(filepath.Join(tree.Path, "wip.txt"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		before := f.workerRequests(first.WorkerID)
		writeTestFile(t, filepath.Join(tree.Path, "index-only.txt"), "staged before interruption")
		gitInCheckout(f.h, tree.Path, "add", "index-only.txt")
		writeTestFile(t, filepath.Join(tree.Path, "shared.txt"), "edited before interruption")
		pids := f.pids(first.WorkerID, other.WorkerID)
		if f.processes != nil && len(pids) == 0 {
			t.Fatal("the fixture held a turn but reported no live owned process")
		}
		f.waitDurable(held.RequestID, f.partial)

		otherTree := f.tree(other.WorkerID)

		f.h.crash()
		recoveries := []writerRecovery{f.watchRecovery(held, tree), f.watchRecovery(other, otherTree)}
		// A runtime process may outlive the service for a while; what the
		// service guarantees is that its restart ends it (ticket 131).
		f.h.startService()
		inspectCtx, stopInspection := context.WithTimeout(f.h.context, 30*time.Second)
		defer stopInspection()
		inspectionHarness := *f.h
		inspectionHarness.context = inspectCtx
		f.requireRecovered(recoveries...)
		f.requireEnded(pids)

		status := cliJSON[testRequest](f.h, "wait", held.RequestID)
		if status.Status != "interrupted" || status.testReceipt != held || !strings.Contains(status.Reply, f.partial) {
			t.Fatalf("recovered request = %+v, want interrupted with the partial reply", status)
		}
		if after := f.workerRequests(first.WorkerID); !slices.Equal(after, before) || !sameCheckout(f.tree(first.WorkerID), tree) {
			t.Errorf("IDs or worktree changed: requests %v -> %v", before, after)
		}
		if gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD") != saved.WIP || readFile(t, filepath.Join(tree.Path, "wip.txt")) != "partial" {
			t.Errorf("the crash changed the commit or lost the uncommitted file")
		}
		recovery := cliJSON[core.CoordinatorRequest](&inspectionHarness, "status", held.RequestID)
		r := recovery.WorktreeRecovery
		if r == nil || r.Path != tree.Path || r.Branch != tree.Branch || r.CurrentBranch != tree.Branch || r.Head != saved.WIP ||
			r.WIPCommit != "" || r.WIPState != "" || !strings.Contains(r.WIPMessage, "No WIP outcome was recorded") ||
			r.NextAction != "Inspect the worktree changes and history before continuing." ||
			recovery.Commits != nil || r.CommitCountReason == "" || recovery.AckID != "" {
			t.Fatalf("interrupted status: %+v, recovery %+v", recovery, r)
		}
		earlier := cliJSON[core.CoordinatorRequest](&inspectionHarness, "status", previous.RequestID)
		if r := earlier.WorktreeRecovery; r == nil || r.WIPCommit != saved.WIP || r.WIPState != "at_head" {
			t.Fatalf("the earlier request lost its recorded WIP: %+v", r)
		}
		changes := cliJSON[core.RequestChanges](&inspectionHarness, "changes", held.RequestID)
		if changes.Acceptance.Ready || !slices.Contains(changes.Worktree.Untracked, "wip.txt") ||
			!slices.Contains(changes.Worktree.Staged.Files, "index-only.txt") ||
			!slices.Contains(changes.Worktree.Unstaged.Files, "shared.txt") ||
			changes.Worktree.Recovery == nil || *changes.Worktree.Recovery != *r {
			t.Fatalf("interrupted changes: %+v", changes)
		}
		f.completed(f.h, f.submit(f.h, other.WorkerID, writerFollow))
		f.requirePrompts(f.write, f.write, f.hold, f.hold, writerFollow)
		if f.actionCount(tree) != 1 {
			t.Errorf("the recovery repeated an action")
		}

		retry := f.submit(f.h, first.WorkerID, writerRetry)
		f.completed(f.h, retry)
		f.requirePrompts(f.write, f.write, f.hold, f.hold, writerFollow, writerRetry)
		if retry.RequestID == held.RequestID || f.actionCount(tree) != 1 {
			t.Errorf("the explicit retry reused the interrupted request or repeated an action")
		}
		if gitInCheckout(f.h, tree.Path, "rev-parse", "HEAD") != saved.WIP ||
			gitInCheckout(f.h, tree.Path, "show", "HEAD:earlier.txt") != "saved by the earlier request" ||
			gitInCheckout(f.h, tree.Path, "show", ":index-only.txt") != "staged before interruption" ||
			readFile(t, filepath.Join(tree.Path, "shared.txt")) != "edited before interruption" ||
			readFile(t, filepath.Join(tree.Path, "wip.txt")) != "partial" {
			t.Fatal("explicit continuation changed the checkpoint, index or files")
		}
	})
}

// TestWriterConformanceCrashBeforeThePromptWasAccepted: the service ends while
// the runtime has not taken the prompt (the fixture withholds it). The request
// ends as interrupted, nothing reached the runtime, and only an explicit retry
// runs. Where the session opens during the worker's startup (rollsBack), the
// interrupted start is rolled back with its checkout and a retry is a new
// start; elsewhere the worker and its checkout stay and a follow-up retries.
func TestWriterConformanceCrashBeforeThePromptWasAccepted(t *testing.T) {
	forEachWriter(t, func(t *testing.T, f *writerFixture) {
		f.gate(true)
		first := f.start(f.h, f.write)
		tree := waitForWritingCheckout(f.h, first.WorkerID)
		if f.atGate != nil {
			pollUntil(t, func() bool { return f.atGate(first.WorkerID) })
		}
		pids := f.pids(first.WorkerID)

		f.h.crash()
		f.gate(false)
		// A rolled-back start removes its checkout while the service restores;
		// a kept worker recovers in the background.
		var recoveries []writerRecovery
		if !f.rollsBack {
			recoveries = append(recoveries, f.watchRecovery(first, tree))
		}
		f.h.startService()
		f.requireRecovered(recoveries...)
		f.requireEnded(pids)

		status := cliJSON[testRequest](f.h, "wait", first.RequestID)
		if status.Status != "interrupted" || status.testReceipt != first {
			t.Fatalf("recovered request = %+v, want interrupted", status)
		}
		// An independent worker starts after the restart.
		other := f.start(f.h, f.write)
		f.completed(f.h, other)
		f.requirePrompts(f.write)

		if f.rollsBack {
			if ids, err := runtimeowner.Pending(runtimeowner.Directory(f.h.stateDir, first.WorkerID)); err != nil || len(ids) != 0 {
				t.Errorf("the interrupted start left attempt records %v (%v)", ids, err)
			}
			if !strings.Contains(status.Error, "Startup was interrupted") {
				t.Errorf("error = %q, want the interrupted startup", status.Error)
			}
			if _, err := os.Stat(tree.Path); !os.IsNotExist(err) {
				t.Errorf("the interrupted start left its checkout %s (%v)", tree.Path, err)
			}
			retry := f.start(f.h, f.write)
			f.completed(f.h, retry)
			f.requirePrompts(f.write, f.write)
			if f.actionCount(f.tree(retry.WorkerID)) != 1 {
				t.Errorf("the new start did not run its action once")
			}
			return
		}
		if !sameCheckout(f.tree(first.WorkerID), tree) || f.actionCount(tree) != 0 {
			t.Errorf("the worker lost its checkout or work ran without a retry")
		}
		retry := f.submit(f.h, first.WorkerID, writerRetry)
		f.completed(f.h, retry)
		f.requirePrompts(f.write, writerRetry)
	})
}

// waitDurable waits until the service's own state holds the text on disk. A
// reply shown live may still be in the service's coalesced write, and a crash
// would lose it; the saved record is what recovery can restore.
func (f *writerFixture) waitDurable(requestID, text string) {
	f.t.Helper()
	path := filepath.Join(f.h.stateDir, requestID+".json")
	pollUntil(f.t, func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		var record struct {
			Request struct {
				RequestID string `json:"request_id"`
				Reply     string `json:"reply"`
			} `json:"request"`
		}
		return json.Unmarshal(data, &record) == nil && record.Request.RequestID == requestID && strings.Contains(record.Request.Reply, text)
	})
}

// requireEnded waits until the processes the crashed service started are gone.
func (f *writerFixture) requireEnded(pids []writerProcess) {
	f.t.Helper()
	if f.heldEnded != nil {
		pollUntil(f.t, f.heldEnded)
	}
	f.requireGone(pids)
}

func (f *writerFixture) pids(workerIDs ...string) []writerProcess {
	if f.processes == nil {
		return nil
	}
	var processes []writerProcess
	for _, workerID := range workerIDs {
		var births map[int]int64
		if f.processBirths != nil {
			births = f.processBirths(workerID)
		}
		for _, pid := range f.processes(workerID) {
			started, err := processgroup.LeaderStart(pid)
			if err != nil {
				f.t.Fatalf("identify fixture process %d: %v", pid, err)
			}
			if started == 0 {
				continue
			}
			if birth, ok := births[pid]; ok {
				if birth == started {
					processes = append(processes, writerProcess{pid: pid, started: birth, recorded: true})
				}
				continue
			}
			owned, ownershipErr := f.usesFixtureWorktree(pid)
			current, err := processgroup.LeaderStart(pid)
			if err != nil {
				f.t.Fatalf("recheck fixture process %d: %v", pid, err)
			}
			if current != started {
				continue
			}
			if ownershipErr != nil {
				f.t.Fatalf("verify fixture process %d: %v", pid, ownershipErr)
			}
			if owned {
				processes = append(processes, writerProcess{pid: pid, started: started})
			}
		}
	}
	f.owned = append(f.owned, processes...)
	return processes
}

// TestWriterConformanceApproval: an open approval is canceled with its request
// and expires with a service crash; its action never runs, and the approval's
// ID stays.
func TestWriterConformanceApproval(t *testing.T) {
	forEachWriter(t, func(t *testing.T, f *writerFixture) {
		if f.approval == "" {
			t.Skip("the fixture cannot ask for an approval: see docs/writer-conformance.md")
		}
		pending := func(receipt testReceipt) observedApproval {
			var found observedApproval
			pollUntil(t, func() bool {
				result := cliJSON[struct{ Approvals []observedApproval }](f.h, "status", receipt.RequestID)
				if len(result.Approvals) != 1 || result.Approvals[0].State != "pending" {
					return false
				}
				found = result.Approvals[0]
				return true
			})
			return found
		}
		args := append([]string{"--ask-approvals"}, f.startArgs...)
		start := func(task string) testReceipt {
			return cliJSON[testReceipt](f.h, append([]string{"start", "--repo", f.h.repo, "--role", "writing", "--task", task}, args...)...)
		}

		// A cancel while the approval is open.
		canceled := start(f.approval)
		approval := pending(canceled)
		cliJSON[cancelReceipt](f.h, "cancel", canceled.WorkerID, "--no-wip")
		status := cliJSON[core.RequestStatus](f.h, "wait", canceled.RequestID)
		if status.Status != "canceled" || len(status.Approvals) != 1 || status.Approvals[0].ID != approval.ID || status.Approvals[0].State != "canceled" {
			t.Fatalf("canceled request = %s, approvals %+v", status.Status, status.Approvals)
		}

		// A crash while the approval is open.
		crashed := start(f.approval)
		approval = pending(crashed)
		pids := f.pids(canceled.WorkerID, crashed.WorkerID)
		canceledTree, crashedTree := f.tree(canceled.WorkerID), f.tree(crashed.WorkerID)
		f.h.crash()
		recoveries := []writerRecovery{f.watchRecovery(canceled, canceledTree), f.watchRecovery(crashed, crashedTree)}
		f.h.startService()
		f.requireRecovered(recoveries...)
		f.requireEnded(pids)
		status = cliJSON[core.RequestStatus](f.h, "wait", crashed.RequestID)
		if status.Status != "interrupted" || len(status.Approvals) != 1 || status.Approvals[0].ID != approval.ID || status.Approvals[0].State != "expired" {
			t.Fatalf("recovered request = %s, approvals %+v", status.Status, status.Approvals)
		}
		// An independent worker runs after the restart.
		f.completed(f.h, f.start(f.h, f.write))
		for _, workerID := range []string{canceled.WorkerID, crashed.WorkerID} {
			if _, err := os.Stat(filepath.Join(f.tree(workerID).Path, f.effect)); !os.IsNotExist(err) {
				t.Errorf("worker %s ran the action that nobody approved: %v", workerID, err)
			}
		}
		f.requirePrompts(f.approval, f.approval, f.write)
	})
}

// TestWriterConformanceDeliveryOfAnInterruptedResult: the result of a writer
// that a crash interrupted returns in a single bundle until acknowledged,
// including concurrent waits, a receiver that leaves without confirming,
// and an older client that cannot confirm.
func TestWriterConformanceDeliveryOfAnInterruptedResult(t *testing.T) {
	forEachWriter(t, func(t *testing.T, f *writerFixture) {
		owner := inClaudeConversation(f.h, deliveryOwnerSession)
		older := withBinary(owner, olderBinary(t))
		first := f.start(owner, f.write)
		completed := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID)
		if completed.Status != "completed" || completed.AckID == "" {
			t.Fatalf("first request = %+v, want completed with an ack", completed)
		}
		// Confirm the previously completed turn before isolating the interrupted
		// result; a targeted read alone no longer consumes its delivery.
		cliJSON[core.DeliveryAck](owner, "ack", completed.AckID)
		held := f.submit(owner, first.WorkerID, f.hold)
		f.holdPartial(held)
		pids := f.pids(first.WorkerID)
		if f.processes != nil && len(pids) == 0 {
			t.Fatal("the fixture held a turn but reported no live owned process")
		}
		f.waitDurable(held.RequestID, f.partial)
		tree := f.tree(first.WorkerID)

		f.h.crash()
		recovery := f.watchRecovery(held, tree)
		f.h.startService()
		f.requireRecovered(recovery)
		f.requireEnded(pids)

		// Two waits at once: one bundle, the request in it once.
		one, two := startWaitAny(owner), startWaitAny(owner)
		sent, repeated := <-one, <-two
		if sent.repeat() {
			sent, repeated = repeated, sent
		}
		interrupted := func(output deliveryOutput) testRequest {
			results := output.requests(t)
			if len(results) != 1 || results[0].testReceipt != held || results[0].Status != "interrupted" {
				t.Fatalf("bundle = %s, want the interrupted request alone", output.output)
			}
			return results[0]
		}
		interrupted(sent)
		interrupted(repeated)
		id := sent.bundle(t)
		if repeated.bundle(t) != id {
			t.Fatalf("the two waits got the bundles %s and %s", id, repeated.bundle(t))
		}

		// The receiver left without confirming, and an older client asks:
		// the same bundle again, and nothing confirmed.
		refused := waitAny(older)
		requireOlderClientRefused(t, refused.err != nil, string(refused.output))
		again := waitAny(owner)
		if again.bundle(t) != id || !again.repeat() || again.content() != sent.content() {
			t.Fatalf("wait without the ack = %s, want bundle %s again", again.output, id)
		}

		// The ack ends it: the interrupted request is not delivered again, and
		// the next result is new. The retry is read through the bundle only.
		confirmed := startWaitAny(owner, "--ack", id)
		requireDeliveryWaitBlocked(t, confirmed)
		// The ack took effect and nothing answered yet, as when its response
		// is lost: the receiver replays the same ID.
		cliJSON[core.DeliveryAck](owner, "ack", id)
		requireDeliveryWaitBlocked(t, confirmed)
		retry := f.submit(owner, first.WorkerID, writerRetry)
		waitForDeliveryWorkerReady(f.h, first.WorkerID)
		next := <-confirmed
		if results := next.requests(t); len(results) != 1 || results[0].testReceipt != retry || next.repeat() {
			t.Fatalf("after the ack = %s, want only the retry in a new bundle", next.output)
		}
		f.requirePrompts(f.write, f.hold, writerRetry)
	})
}

// ---- Codex ----

// writerModel is the local model server of the Codex fixture: it answers the
// tasks of the matrix and records each turn's task.
type writerModel struct {
	mu      sync.Mutex
	prompts []string
	ended   atomic.Int32
	held    atomic.Int32
}

func openCodexWriter(t *testing.T) *writerFixture {
	t.Helper()
	model := &writerModel{}
	gate := filepath.Join(t.TempDir(), "gate")
	real := harnessCodexBinary(t)
	wrapper := filepath.Join(filepath.Dir(gate), "codex")
	// The wrapper stands at the gate before it starts the real App Server.
	script := "#!/bin/sh\nif [ \"$1\" = app-server ]; then\n  while [ -e " + shellPath(gate) + " ]; do sleep 0.05; done\nfi\nexec " + shellPath(real) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", wrapper)
	h := newHarness(t, http.HandlerFunc(model.serve))
	return &writerFixture{
		h: h, runtime: "codex", write: writerWrite, hold: codexHold, partial: writerPartial,
		approval: writerApproval, effect: "approval-check",
		prompts: model.received,
		run: func(commands ...string) string {
			encoded, _ := json.Marshal(commands)
			return codexCommands + string(encoded)
		},
		heldEnded: func() bool { return model.ended.Load() >= model.held.Load() },
		gate: func(on bool) {
			if on {
				if err := os.WriteFile(gate, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				_ = os.Remove(gate)
			}
		},
	}
}

func (m *writerModel) received() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.prompts)
}

func (m *writerModel) serve(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Input []struct {
			Type, Role string
			Content    []struct{ Text string }
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	task, answered, outputs := "", false, 0
	for _, item := range payload.Input {
		if item.Role == "user" && len(item.Content) > 0 {
			task, answered, outputs = taskWithoutRevision(item.Content[len(item.Content)-1].Text), false, 0
		}
		if item.Type == "function_call_output" {
			answered = true
			outputs++
		}
	}
	if !answered {
		m.mu.Lock()
		m.prompts = append(m.prompts, task)
		m.mu.Unlock()
	}
	command := func(id, arguments string) {
		writeResponse(w, "response-"+id, map[string]any{"id": "call-" + id, "type": "function_call", "name": "exec_command", "call_id": id, "arguments": arguments})
	}
	var commands []string
	if list, ok := strings.CutPrefix(task, codexCommands); ok {
		if err := json.Unmarshal([]byte(list), &commands); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	switch {
	case outputs < len(commands):
		// A Git command goes to the broker's tool, any other to the shell.
		id := fmt.Sprintf("run-%d-%d", len(payload.Input), outputs)
		name, argument := "exec_command", "cmd"
		if strings.HasPrefix(commands[outputs], "git ") {
			name, argument = "worktree_git", "command"
		}
		arguments, _ := json.Marshal(map[string]any{argument: commands[outputs]})
		writeResponse(w, "response-"+id, map[string]any{"id": "call-" + id, "type": "function_call", "name": name, "call_id": id, "arguments": string(arguments)})
	case task == writerWrite && !answered:
		command("write", `{"cmd":"echo write >> `+writerActions+`","login":false}`)
	case task == writerApproval && !answered:
		command("approval", `{"cmd":"touch approval-check","justification":"Conformance","sandbox_permissions":"require_escalated","login":false}`)
	case task == codexHold:
		m.held.Add(1)
		defer m.ended.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"hold"}}`,
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"answer","type":"message","role":"assistant","content":[],"status":"in_progress"}}`,
			`{"type":"response.content_part.added","item_id":"answer","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
			`{"type":"response.output_text.delta","item_id":"answer","output_index":0,"content_index":0,"delta":"` + writerPartial + `"}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	default:
		conversationReply(w, "done", "Done: "+task)
	}
}

// ---- Claude Code ----

// fakeClaudeWriter is a Claude Code CLI for writing workers, built on the
// control protocol of claudeControlFixture. It logs each prompt it receives
// and the actions of its write task in the worktree it runs in, holds the
// hold task with partial output, asks for the approval of the approval task
// and stands at a gate before it speaks while the gate file exists.
func fakeClaudeWriter(t *testing.T) {
	t.Helper()
	profile := t.TempDir()
	script := `#!/bin/sh
set -eu
case "$1" in
--version) printf '%s\n' '2.1.332 (Claude Code)'; exit ;;
--restricted) printf '%s\n' '{"loggedIn":true,"apiProvider":"firstParty"}'; exit ;;
--print) ;;
*) exit 1 ;;
esac
n=0
if [ -e ` + writerGate + ` ]; then printf '%s\n' "$$" > ` + claudeGateReached + `; fi
while [ -e ` + writerGate + ` ] && [ "$n" -lt 1200 ]; do sleep 0.05; n=$((n + 1)); done

last=
for argument; do
    last=$argument
done
session_id=$last

init_event() {
    printf '{"type":"system","subtype":"init","session_id":"%s","permissionMode":"acceptEdits","tools":["Write","Read","Glob","Grep","Edit","Bash"],"mcp_servers":[],"model":"claude-fixture"}\n' "$session_id"
}
result_event() {
    printf '{"type":"result","subtype":"success","session_id":"%s","num_turns":%s,"result":"%s"}\n' "$session_id" "$1" "$2"
}

IFS= read -r initialize
printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"initialize","response":{}}}'
IFS= read -r bootstrap
init_event
result_event 0 ""

IFS= read -r task
printf '%s\t%s\n' "$$" "$task" >> ` + conformancePromptLog + `
init_event
latest=
shortest=${#task}
for candidate in '` + writerWrite + `' '` + writerFollow + `' '` + writerRetry + `' '` + claudeHold + `' '` + writerApproval + `'; do
    case "$task" in
        *"$candidate"*)
            suffix=${task##*"$candidate"}
            if [ -z "$latest" ] || [ "${#suffix}" -lt "$shortest" ]; then
                latest=$candidate
                shortest=${#suffix}
            fi
            ;;
    esac
done
case "$latest" in
'` + writerWrite + `') echo write >> ` + writerActions + ` ;;
'` + claudeHold + `')
    printf '{"type":"assistant","session_id":"%s","message":{"id":"msg_hold","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":1,"output_tokens":1}}}\n' "$session_id"
    printf '{"type":"stream_event","session_id":"%s","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + writerPartial + `"}}}\n' "$session_id"
    exec /bin/sleep 120
    ;;
'` + writerApproval + `')
    input='{"command":"touch approval-check","description":"Conformance","run_in_background":true}'
    printf '{"type":"assistant","session_id":"%s","message":{"content":[{"type":"tool_use","id":"tool-1","name":"Bash","input":%s}]}}\n' "$session_id" "$input"
    printf '{"type":"control_request","request_id":"request-1","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"tool-1","input":%s}}\n' "$input"
    IFS= read -r answer
    case "$answer" in
        *'"behavior":"allow"'*) touch approval-check ;;
        *) result_event 1 "Not approved."; exit 0 ;;
    esac
    ;;
esac
result_event 1 "Done."
if IFS= read -r unexpected; then exit 9; fi
exit 0
`
	fixture := filepath.Join(profile, "claude")
	if err := os.WriteFile(fixture, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", fixture)
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
}

func openClaudeCodeWriter(t *testing.T) *writerFixture {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS sandbox")
	}
	fakeClaudeWriter(t)
	h := newSessionFixture(t)
	gate := repoGate(h)
	return &writerFixture{
		h: h, runtime: "claude-code", startArgs: []string{"--runtime", "claude-code"},
		write: writerWrite, hold: claudeHold, partial: writerPartial,
		approval: writerApproval, effect: "approval-check",
		prompts: func() []string { return worktreePrompts(h) },
		processes: func(workerID string) []int {
			pids := worktreePIDs(h, workerID)
			for _, line := range worktreeLog(h, workerID, claudeGateReached) {
				if pid, err := strconv.Atoi(line); err == nil && !slices.Contains(pids, pid) {
					pids = append(pids, pid)
				}
			}
			return pids
		},
		cancelEnds: true,
		// Claude Code opens its session at startup, but the fixture's
		// --print gate is inside Run, after the startup has finished. Wait
		// for that gate to distinguish it from an interrupted startup.
		atGate: func(workerID string) bool {
			return len(worktreeLog(h, workerID, claudeGateReached)) > 0
		},
		gate: func(on bool) {
			gate(on)
			if !on {
				// The worker's active checkout survives the crash, so the
				// fixture gate must also open there before an explicit retry.
				for _, depth := range []string{"*", "*/*"} {
					paths, err := filepath.Glob(filepath.Join(h.stateDir, "worktrees", depth, writerGate))
					if err != nil {
						t.Fatal(err)
					}
					for _, path := range paths {
						if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
							t.Fatal(err)
						}
					}
				}
			}
		},
	}
}

// repoGate withholds a runtime through a file of the repository: the fixture
// stands still while its worktree holds .fixture-gate. Committing it gives
// every new worktree the gate; removing it opens the gate for new worktrees.
// A worktree that exists keeps its clean, committed state, so a rollback can
// remove it; the fixture it holds stops after a bounded time or with its
// checkout.
func repoGate(h *harness) func(bool) {
	return func(on bool) {
		h.t.Helper()
		path := filepath.Join(h.repo, writerGate)
		if on {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				h.t.Fatal(err)
			}
			gitInCheckout(h, h.repo, "add", writerGate)
			gitInCheckout(h, h.repo, "commit", "-m", "Close the gate")
			return
		}
		gitInCheckout(h, h.repo, "rm", "-q", writerGate)
		gitInCheckout(h, h.repo, "commit", "-m", "Open the gate")
	}
}

// worktreeLog reads the lines the fixture runtimes logged in the worktrees.
func worktreeLog(h *harness, workerID, name string) []string {
	var lines []string
	for _, worker := range cliJSON[listedWorktrees](h, "list").Workers {
		if worker.Worktree == nil || (workerID != "" && worker.ID != workerID) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(worker.Worktree.Path, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			h.t.Fatal(err)
		}
		lines = append(lines, strings.Split(strings.TrimSpace(string(data)), "\n")...)
	}
	return lines
}

func worktreePrompts(h *harness) []string {
	const workerID = ""
	var prompts []string
	for _, line := range worktreeLog(h, workerID, conformancePromptLog) {
		_, text, _ := strings.Cut(line, "\t")
		// OpenCode logs its birth time as well, since its process runs in
		// the private runtime directory. Claude Code logs PID and task only.
		if birth, task, ok := strings.Cut(text, "\t"); ok {
			if _, err := strconv.ParseInt(birth, 10, 64); err == nil {
				text = task
			}
		}
		prompts = append(prompts, text)
	}
	return prompts
}

func worktreePIDs(h *harness, workerID string) []int {
	var pids []int
	for _, line := range worktreeLog(h, workerID, conformancePromptLog) {
		pid, _, _ := strings.Cut(line, "\t")
		if number, err := strconv.Atoi(pid); err == nil && !slices.Contains(pids, number) {
			pids = append(pids, number)
		}
	}
	return pids
}

func worktreeProcessBirths(h *harness, workerID string) map[int]int64 {
	births := make(map[int]int64)
	for _, line := range worktreeLog(h, workerID, conformancePromptLog) {
		pid, remainder, _ := strings.Cut(line, "\t")
		birth, _, _ := strings.Cut(remainder, "\t")
		number, pidErr := strconv.Atoi(pid)
		started, birthErr := strconv.ParseInt(birth, 10, 64)
		if pidErr == nil && birthErr == nil && started > 0 {
			births[number] = started
		}
	}
	return births
}

// ---- OpenCode ----

func openOpenCodeWriter(t *testing.T) *writerFixture {
	t.Helper()
	h := newOpenCodeFixture(t)
	return &writerFixture{
		h: h, runtime: "opencode", startArgs: []string{"--runtime", "opencode", "--model", conformanceWriterModel},
		write: conformanceWriteTask, hold: "Wait for cancel.", partial: "Working on the first request.",
		approval: conformanceApprovalTask, effect: conformanceApprovalEffect,
		// The fixture logs the prompts of a repository that commits this file.
		prepare: func() {
			if err := os.WriteFile(filepath.Join(h.repo, conformanceRecord), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			gitInCheckout(h, h.repo, "add", conformanceRecord)
			gitInCheckout(h, h.repo, "commit", "-m", "Record the prompts")
		},
		prompts:       func() []string { return worktreePrompts(h) },
		processes:     func(workerID string) []int { return worktreePIDs(h, workerID) },
		processBirths: func(workerID string) map[int]int64 { return worktreeProcessBirths(h, workerID) },
		gate:          repoGate(h),
		rollsBack:     true,
	}
}

// ---- Copilot ----

// copilotLogEntry is a line of the fake Copilot's log: a start (args, pid) or
// a message it received.
type copilotLogEntry struct {
	PID    int      `json:"pid"`
	Args   []string `json:"args"`
	Method string   `json:"method"`
	Params struct {
		Prompt []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	} `json:"params"`
}

// copilotStarts are the PIDs of the fake Copilot processes of a worker; a log
// that does not exist yet means that none started.
func copilotStarts(log, workerID string) []int {
	data, err := os.ReadFile(log)
	if err != nil {
		return nil
	}
	var pids []int
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var entry struct {
			Args []string `json:"args"`
			PID  int      `json:"pid"`
			Home string   `json:"home"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Args != nil && filepath.Base(entry.Home) == workerID {
			pids = append(pids, entry.PID)
		}
	}
	return pids
}

func openCopilotWriter(t *testing.T) *writerFixture {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS sandbox")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "fake.log")
	copilottest.Install(t, executable)
	copilottest.Set(t, copilottest.LogVariable, log)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	h := newHarness(t, http.NotFoundHandler())
	entries := func() []copilotLogEntry {
		data, _ := os.ReadFile(log)
		var entries []copilotLogEntry
		for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			var entry copilotLogEntry
			if json.Unmarshal([]byte(line), &entry) == nil {
				entries = append(entries, entry)
			}
		}
		return entries
	}
	return &writerFixture{
		h: h, runtime: "copilot", startArgs: []string{"--runtime", "copilot", "--model", "gpt-6.2-sol"},
		write: copilottest.Steps(copilottest.Step{Run: "echo write >> " + writerActions}),
		hold:  copilottest.WaitTask, partial: "Waiting.",
		prompts: func() []string {
			var prompts []string
			for _, entry := range entries() {
				// The service's own sandbox policy probe is no work of the worker.
				if entry.Method == "session/prompt" && len(entry.Params.Prompt) == 1 && entry.Params.Prompt[0].Text != copilottest.PolicyCommand {
					prompts = append(prompts, entry.Params.Prompt[0].Text)
				}
			}
			return prompts
		},
		run: func(commands ...string) string {
			var steps []copilottest.Step
			for _, command := range commands {
				step := copilottest.Step{Run: command}
				if strings.HasPrefix(command, "git ") {
					step = copilottest.Step{Git: command}
				}
				steps = append(steps, step)
			}
			return copilottest.Steps(steps...)
		},
		processes:  func(workerID string) []int { return copilotStarts(log, workerID) },
		atGate:     func(workerID string) bool { return len(copilotStarts(log, workerID)) > 0 },
		cancelEnds: true,
		gate: func(on bool) {
			scenario := ""
			if on {
				scenario = copilottest.SilentSessionNew
			}
			copilottest.Set(t, copilottest.ScenarioVariable, scenario)
		},
		rollsBack: true,
	}
}
