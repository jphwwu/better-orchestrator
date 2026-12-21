package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// ownerBackend stands for the runtimes whose adapters have no LeftoverEnder of
// their own (Codex, Claude Code, OpenCode): what the service checks after a
// crash is the attempt record alone. begin, when set, is a start that fails
// after it saved its record.
type ownerBackend struct {
	runs  *atomic.Int32
	begin func(d worker.Descriptor) error
}

func (ownerBackend) PreparesAtStart() bool { return false }

func (ownerBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b ownerBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	req.PromptSent()
	b.runs.Add(1)
	if err := os.WriteFile(filepath.Join(req.Checkout, "partial.txt"), []byte(req.RequestID), 0o644); err != nil {
		return nil, "", err
	}
	if b.begin != nil {
		if err := b.begin(req.Descriptor); err != nil {
			return nil, "", err
		}
	}
	return enderOnlySession{shutdownSession{reusable: true}, new(atomic.Bool)}, "Done.", nil
}

type ownerFixture struct {
	*copilotFixture
	runs *atomic.Int32
}

func newOwnerFixture(t *testing.T, begin func(worker.Descriptor) error) *ownerFixture {
	t.Helper()
	f := &ownerFixture{
		copilotFixture: &copilotFixture{stateDir: t.TempDir(), repo: initStartupTestRepository(t)}, runs: new(atomic.Int32),
	}
	gitFixture(t, f.repo, "config", "user.name", "Fixture")
	gitFixture(t, f.repo, "config", "user.email", "fixture@example.invalid")
	backend := ownerBackend{runs: f.runs, begin: begin}
	replaceBackends(t, f.stateDir, func(s *Service, previous func(*Service) *worker.Registry) *worker.Registry {
		registry := previous(s)
		for _, runtime := range []worker.Runtime{worker.OpenCode, worker.Codex, worker.ClaudeCode} {
			registry.Register(runtime, backend)
		}
		return registry
	})
	f.service = f.open(t)
	return f
}

var ownerRuntimes = []struct {
	runtime Runtime
	model   string
}{
	{RuntimeOpenCode, "provider/one"},
	{RuntimeCodex, "gpt-6.2-sol"},
	{RuntimeClaudeCode, "sonnet"},
}

func (f *ownerFixture) start(t *testing.T, runtime Runtime, model string) Receipt {
	t.Helper()
	receipt, err := f.service.Start(StartInput{Repository: f.repo, Runtime: runtime, Role: writing, Model: model, Task: "Write."})
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

// crash stops the service the way its death leaves the state, and starts the
// next one after change.
func (f *ownerFixture) crash(t *testing.T, change func()) {
	t.Helper()
	f.reopen(t, change)
}

func (f *ownerFixture) records(workerID string) string {
	return runtimeowner.Directory(f.stateDir, workerID)
}

// runtimeProcess is a real process that leads a group of its own, as a
// runtime's does, reaped by a goroutine so that its end shows.
type runtimeProcess struct {
	cmd    *exec.Cmd
	exited chan struct{}
}

func startRuntimeProcess(t *testing.T) *runtimeProcess {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exec /bin/sleep 600")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &runtimeProcess{cmd: cmd, exited: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(p.exited) }()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-p.exited })
	return p
}

func (p *runtimeProcess) running() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

func (p *runtimeProcess) identity(t *testing.T) (pid int, started int64) {
	t.Helper()
	started, err := processgroup.LeaderStart(p.cmd.Process.Pid)
	if err != nil || started == 0 {
		t.Fatalf("start time of %d: %d, %v", p.cmd.Process.Pid, started, err)
	}
	return p.cmd.Process.Pid, started
}

// endedService is the identity of a service process that ran and was reaped.
func endedService(t *testing.T) runtimeowner.Process {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return runtimeowner.Process{PID: cmd.ProcessState.Pid(), Started: 1}
}

// leave writes the record a service that died left for the worker. change
// fills what the record names.
func (f *ownerFixture) leave(t *testing.T, workerID, attempt string, change func(*runtimeowner.Record)) string {
	t.Helper()
	record := runtimeowner.Record{Version: 1, Attempt: attempt, Runtime: "fixture", Service: endedService(t)}
	change(&record)
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	dir := f.records(workerID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, attempt+".json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// After a crash the same rule applies to every runtime: a process of the
// recorded identity is ended and the worktree is used again.
func TestCrashedRuntimeProcessIsEndedBeforeTheWorktreeIsUsedAgain(t *testing.T) {
	for _, test := range ownerRuntimes {
		t.Run(string(test.runtime), func(t *testing.T) {
			f := newOwnerFixture(t, nil)
			receipt := f.start(t, test.runtime, test.model)
			if status := f.wait(t, receipt.RequestID); status.Status != completed {
				t.Fatalf("start = %s %q", status.Status, status.Error)
			}
			old := startRuntimeProcess(t)
			pid, started := old.identity(t)
			path := f.leave(t, receipt.WorkerID, "00000000000000a1", func(r *runtimeowner.Record) { r.Group, r.Started = pid, started })

			f.crash(t, func() {})
			pollCondition(t, func() bool { return !old.running() && !exists(path) })

			next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			if status := f.wait(t, next.RequestID); status.Status != completed {
				t.Errorf("next request = %s %q, want it to run once the process ended", status.Status, status.Error)
			}
		})
	}
}

// A process that only has the recorded number is nobody's business, and the
// worktree is free: the recorded process is proved gone.
func TestReusedProcessNumberIsNeitherEndedNorHeld(t *testing.T) {
	for _, test := range ownerRuntimes {
		t.Run(string(test.runtime), func(t *testing.T) {
			f := newOwnerFixture(t, nil)
			receipt := f.start(t, test.runtime, test.model)
			f.wait(t, receipt.RequestID)
			stranger := startRuntimeProcess(t)
			pid, started := stranger.identity(t)
			path := f.leave(t, receipt.WorkerID, "00000000000000a2", func(r *runtimeowner.Record) { r.Group, r.Started = pid, started+1 })

			f.crash(t, func() {})
			pollCondition(t, func() bool { return !exists(path) })
			if !stranger.running() {
				t.Fatal("a process that only had the recorded number was ended")
			}
			next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			if status := f.wait(t, next.RequestID); status.Status != completed {
				t.Errorf("next request = %s %q", status.Status, status.Error)
			}
		})
	}
}

// What cannot be told holds the worktree, and the evidence that arrives later
// releases it without anybody's help.
func TestUnknownOwnershipHoldsTheWorktreeUntilLaterEvidenceProvesTheEnd(t *testing.T) {
	for _, test := range ownerRuntimes {
		t.Run(string(test.runtime), func(t *testing.T) {
			f := newOwnerFixture(t, nil)
			receipt := f.start(t, test.runtime, test.model)
			f.wait(t, receipt.RequestID)
			tree := f.worktree(t, receipt.WorkerID)
			// Another service, which still runs, made the record.
			other := startRuntimeProcess(t)
			pid, started := other.identity(t)
			path := f.leave(t, receipt.WorkerID, "00000000000000a3", func(r *runtimeowner.Record) {
				r.Service = runtimeowner.Process{PID: pid, Started: started}
			})
			f.crash(t, func() {})

			next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			status := f.wait(t, next.RequestID)
			if status.Status != failed || !strings.Contains(status.Error, "still runs") || status.WIPCommit != "" {
				t.Fatalf("next request = %s %q, WIP %q; want it refused with the reason", status.Status, status.Error, status.WIPCommit)
			}
			if got := f.runs.Load(); got != 1 {
				t.Errorf("%d requests ran in the held worktree", got)
			}
			if outcome, err := f.service.Status(next.RequestID); err != nil || outcome.WorktreeOutcome != "unknown" {
				t.Errorf("outcome = %q, %v; want nothing read from the worktree", outcome.WorktreeOutcome, err)
			}
			if head := gitFixture(t, tree.Path, "rev-parse", "HEAD"); head != tree.BaseCommit {
				t.Errorf("HEAD = %s, want no commit", head)
			}
			if !other.running() || !exists(path) {
				t.Fatal("the service that still runs, or its record, was touched")
			}

			// That service ends: a new look proves it, and the record goes.
			_ = syscall.Kill(-other.cmd.Process.Pid, syscall.SIGKILL)
			<-other.exited
			retry, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Again."}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			if status := f.wait(t, retry.RequestID); status.Status != completed || exists(path) {
				t.Errorf("request after the evidence = %s %q, record kept = %v", status.Status, status.Error, exists(path))
			}
		})
	}
}

// A listing that failed at the start is no empty listing: what could not be
// read then is settled before the worktree is free.
func TestRecordsThatCouldNotBeListedAtTheStartAreSettledOnceReadable(t *testing.T) {
	f := newOwnerFixture(t, nil)
	receipt := f.start(t, RuntimeOpenCode, "provider/one")
	f.wait(t, receipt.RequestID)
	old := startRuntimeProcess(t)
	pid, started := old.identity(t)
	path := f.leave(t, receipt.WorkerID, "00000000000000a4", func(r *runtimeowner.Record) { r.Group, r.Started = pid, started })
	dir := f.records(receipt.WorkerID)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	f.crash(t, func() {
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
	})
	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != failed || !strings.Contains(status.Error, "list the runtime attempt records") {
		t.Fatalf("request = %s %q, want it held for the listing", status.Status, status.Error)
	}
	if !old.running() {
		t.Fatal("a process was ended without the record that names it")
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	retry, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Again."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, retry.RequestID); status.Status != completed {
		t.Fatalf("request = %s %q", status.Status, status.Error)
	}
	if old.running() || exists(path) {
		t.Errorf("the record that could not be read was skipped: process runs = %v, record kept = %v", old.running(), exists(path))
	}
}

// A damaged record, one of another build, and files that are none of the
// attempts' are unknown evidence, and the recovery rule of the documentation
// (remove the record after looking) frees the worktree.
func TestDamagedAndForeignRecordsHoldTheWorktreeUntilTheyAreRemoved(t *testing.T) {
	f := newOwnerFixture(t, nil)
	receipt := f.start(t, RuntimeCodex, "gpt-6.2-sol")
	f.wait(t, receipt.RequestID)
	dir := f.records(receipt.WorkerID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	damaged := filepath.Join(dir, "00000000000000a5.json")
	foreign := filepath.Join(dir, "notes.txt")
	for _, path := range []string{damaged, foreign} {
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.crash(t, func() {})

	submit := func() RequestStatus {
		next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		return f.wait(t, next.RequestID)
	}
	if status := submit(); status.Status != failed || !strings.Contains(status.Error, "damaged") || !strings.Contains(status.Error, "notes.txt") {
		t.Fatalf("request = %s %q, want both named", status.Status, status.Error)
	}
	if err := os.Remove(damaged); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	if status := submit(); status.Status != completed {
		t.Errorf("request after the recovery = %s %q", status.Status, status.Error)
	}
}

// A start that failed after it saved its record, with no session, gives the
// request no look at the worktree and no WIP commit until the attempt is
// settled.
func TestFailedStartWithAnUnsettledAttemptLetsNothingBeReadOrCommitted(t *testing.T) {
	var attempts atomic.Int32
	f := newOwnerFixture(t, func(d worker.Descriptor) error {
		if attempts.Add(1) > 1 {
			return nil
		}
		// The record is saved, and the process's identity is not.
		if _, err := runtimeowner.Begin(d.OwnerDirectory, "fixture", nil, true); err != nil {
			return err
		}
		return errors.New("the runtime did not open")
	})
	receipt := f.start(t, RuntimeCodex, "gpt-6.2-sol")
	status := f.wait(t, receipt.RequestID)
	tree := f.worktree(t, receipt.WorkerID)
	if status.Status != failed || !strings.Contains(status.Error, "did not open") || !strings.Contains(status.Error, "did not save the process's identity") {
		t.Fatalf("start = %s %q, want both reasons", status.Status, status.Error)
	}
	if status.WIPCommit != "" {
		t.Errorf("WIP commit %q of a worktree that may still change", status.WIPCommit)
	}
	if outcome, err := f.service.Status(receipt.RequestID); err != nil || outcome.WorktreeOutcome != "unknown" || outcome.Commits != nil || outcome.Uncommitted != nil {
		t.Errorf("outcome = %+v, %v; want nothing read from the worktree", outcome.RequestWorktreeOutcome, err)
	}
	if head := gitFixture(t, tree.Path, "rev-parse", "HEAD"); head != tree.BaseCommit {
		t.Errorf("HEAD = %s, want no commit", head)
	}
	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Go on."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != failed || f.runs.Load() != 1 {
		t.Errorf("next request = %s %q after %d runs, want it refused", status.Status, status.Error, f.runs.Load())
	}
}

// A failed open can add a new attempt while a service-restart sweep is running.
func TestSettlementRetainsAnAttemptAddedDuringItsSweep(t *testing.T) {
	t.Parallel()
	service := &Service{}
	started, release := make(chan struct{}), make(chan struct{})
	var firstCalls atomic.Int32
	run := &workerRun{leftovers: func(context.Context) error {
		if firstCalls.Add(1) == 1 {
			close(started)
			<-release
		}
		return nil
	}}
	result := make(chan error, 1)
	go func() { result <- service.settleWorktree(t.Context(), run, nil) }()
	<-started
	var confirmed atomic.Bool
	service.mu.Lock()
	run.addLeftoversLocked(func(context.Context) error {
		if !confirmed.Load() {
			return errors.New("the failed open is still unsettled")
		}
		return nil
	})
	service.mu.Unlock()
	close(release)
	if err := <-result; err == nil {
		t.Fatal("the first sweep released the worktree despite new evidence")
	}
	if err := service.settleWorktree(t.Context(), run, nil); err == nil || !strings.Contains(err.Error(), "the failed open is still unsettled") {
		t.Fatalf("next settlement = %v; want the newly added attempt", err)
	}
	confirmed.Store(true)
	if err := service.settleWorktree(t.Context(), run, nil); err != nil {
		t.Fatalf("settlement after confirmation = %v", err)
	}
}
