package core

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const xcodebuildTest = "xcodebuild test -scheme App -destination 'platform=iOS Simulator,name=iPhone 17'"

// slotStores opens two stores on one slot directory: the service's and one
// that stands for another service of the same state root.
func slotStores(t *testing.T, limit int) (service, other *heavyslots.Store) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "heavy-slots")
	open := func() *heavyslots.Store {
		store, err := heavyslots.Open(dir, func() int { return limit })
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	return open(), open()
}

// holdSlots takes n slots in store and returns their release.
func holdSlots(t *testing.T, store *heavyslots.Store, n int) func() {
	t.Helper()
	var slots []*heavyslots.Slot
	for range n {
		slot, err := store.Acquire(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		slots = append(slots, slot)
	}
	release := func() {
		for _, slot := range slots {
			slot.Release()
		}
	}
	t.Cleanup(release)
	return release
}

type countingSlotBackend struct {
	silenceBackend
	worker.UnthrottledCommands
}

// startSlotFixture starts one worker of the runtime whose service shares the
// slot directory, with a short stall limit.
func startSlotFixture(t *testing.T, rt Runtime, store *heavyslots.Store) *silenceFixture {
	t.Helper()
	backend := silenceBackend{script: make(chan func(worker.Request))}
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.SetStallLimit(stallLimit)
	service.SetHeavySlots(store)
	var adapter worker.Backend = backend
	if rt == RuntimeCodex {
		adapter = countingSlotBackend{backend, &codex.Backend{}}
	}
	service.backends.Register(worker.Runtime(rt), adapter)
	f := &silenceFixture{t: t, service: service, script: backend.script}
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})
	t.Cleanup(f.end)

	f.receipt, err = service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: rt, Task: "Build the app.",
		WorkerOwner: WorkerOwner{OwnerID: stallOwner}})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *silenceFixture) heavySlotStatus() (*HeavySlotStatus, *HeavySlotStatus) {
	f.t.Helper()
	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil {
		f.t.Fatal(err)
	}
	var listed *HeavySlotStatus
	for _, w := range f.service.ListWorkers(stallOwner, false).Workers {
		if w.ID == f.receipt.WorkerID {
			listed = w.HeavySlot
		}
	}
	return status.HeavySlot, listed
}

func (f *silenceFixture) waitForHeavySlotStatus(want HeavySlotStatus) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, listed := f.heavySlotStatus()
		if status != nil && *status == want && listed != nil && *listed == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	status, listed := f.heavySlotStatus()
	f.t.Fatalf("heavy slot in status %+v and list %+v, want %+v", status, listed, want)
}

type slotResult struct {
	release func()
	err     error
}

func takeHeavySlot(ctx context.Context, req worker.Request, command string) <-chan slotResult {
	done := make(chan slotResult, 1)
	go func() {
		release, err := req.HeavySlotGate.Wait(ctx, command)
		done <- slotResult{release, err}
	}()
	return done
}

func TestHostRunWaitsForASlotVisiblyWithoutStallingOrWakingWait(t *testing.T) {
	store, other := slotStores(t, 1)
	releaseOther := holdSlots(t, other, 1)
	f := startSlotFixture(t, RuntimeClaudeCode, store)
	var got <-chan slotResult
	f.do(func(req worker.Request) {
		req.PromptSent()
		got = takeHeavySlot(req.Cancel, req, xcodebuildTest)
	})

	f.waitForHeavySlotStatus(HeavySlotStatus{Waiting: true, Running: 1, Limit: 1, Position: 1})
	// The runtime's own updates of the waiting call keep the wait in view.
	f.do(func(req worker.Request) {
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "call", Kind: "exec", Call: xcodebuildTest,
			Activity: "Running xcodebuild test", Status: "running"})
	})
	if activity := f.activity(); activity != "Waiting for a heavy-command slot (1 running)" {
		t.Fatalf("activity = %q", activity)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*stallLimit)
	defer cancel()
	if status, err := f.waitWithStalls(ctx, nil, ""); err == nil {
		t.Fatalf("the slot wait woke wait: %+v", status.Stalled)
	}
	if stall := f.stall(); stall != nil {
		t.Fatalf("the slot wait counts as a stall: %+v", stall)
	}

	releaseOther()
	result := <-got
	if result.err != nil {
		t.Fatal(result.err)
	}
	f.waitForHeavySlotStatus(HeavySlotStatus{Running: 1, Limit: 1})
	if activity := f.activity(); activity != "Running xcodebuild test" {
		t.Fatalf("activity once the command runs = %q", activity)
	}
	result.release()
	if status, listed := f.heavySlotStatus(); status != nil || listed != nil {
		t.Fatalf("after the run: status %+v, list %+v", status, listed)
	}
}

func TestNonHeavyCommandNeverWaitsForASlot(t *testing.T) {
	store, other := slotStores(t, 1)
	holdSlots(t, other, 1)
	f := startSlotFixture(t, RuntimeOpenCode, store)
	f.do(func(req worker.Request) {
		release, err := req.HeavySlotGate.Wait(req.Cancel, "go test ./...")
		if err != nil {
			t.Error(err)
		}
		release()
	})
}

func TestCommandCanceledWhileWaitingNeverGetsASlot(t *testing.T) {
	store, other := slotStores(t, 1)
	releaseOther := holdSlots(t, other, 1)
	f := startSlotFixture(t, RuntimeOpenCode, store)
	var got <-chan slotResult
	f.do(func(req worker.Request) { got = takeHeavySlot(req.Cancel, req, xcodebuildTest) })
	f.waitForHeavySlotStatus(HeavySlotStatus{Waiting: true, Running: 1, Limit: 1, Position: 1})

	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	result := <-got
	if result.err == nil {
		result.release()
		t.Fatal("the canceled command got a slot")
	}
	releaseOther()
	if usage := other.Usage(); usage.Running != 0 {
		t.Fatalf("running = %d after the cancel", usage.Running)
	}
}

// pendingHeavyApproval makes the backend ask to run xcodebuildTest in the
// runtime's own sandbox and returns the decisions it receives.
func pendingHeavyApproval(f *silenceFixture) <-chan runtime.Decision {
	decided := make(chan runtime.Decision, 1)
	f.do(func(req worker.Request) {
		req.PromptSent()
		req.Approvals.Pending("server-1", runtime.Operation{ItemID: "call", Kind: "command", Command: xcodebuildTest, Purpose: "test", Rights: "once"},
			func(decision runtime.Decision) error { decided <- decision; return nil })
	})
	return decided
}

func (f *silenceFixture) allowPending() {
	f.t.Helper()
	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil || len(status.Approvals) != 1 {
		f.t.Fatalf("approvals %+v, %v", status.Approvals, err)
	}
	if err := f.service.DecideApproval(status.Approvals[0].ID, DecisionAllow); err != nil {
		f.t.Fatal(err)
	}
}

func TestRuntimeRunCommandHoldsASlotFromTheAllowToItsResult(t *testing.T) {
	store, other := slotStores(t, 1)
	releaseOther := holdSlots(t, other, 1)
	f := startSlotFixture(t, RuntimeClaudeCode, store)
	decided := pendingHeavyApproval(f)
	f.allowPending()

	select {
	case decision := <-decided:
		t.Fatalf("the runtime got %v before a slot was free", decision)
	case <-time.After(300 * time.Millisecond):
	}
	f.waitForHeavySlotStatus(HeavySlotStatus{Waiting: true, Running: 1, Limit: 1, Position: 1})

	releaseOther()
	if decision := <-decided; decision != runtime.AllowOnce {
		t.Fatalf("decision = %v", decision)
	}
	if usage := other.Usage(); usage.Running != 1 {
		t.Fatalf("running while the runtime runs it = %d", usage.Running)
	}
	f.do(func(req worker.Request) { req.Approvals.Completed("call", "completed", nil) })
	if usage := other.Usage(); usage.Running != 0 {
		t.Fatalf("running after the tool's result = %d", usage.Running)
	}
}

func TestRuntimeRunSlotIsFreedWhenTheRequestIsCanceled(t *testing.T) {
	store, other := slotStores(t, 1)
	f := startSlotFixture(t, RuntimeOpenCode, store)
	decided := pendingHeavyApproval(f)
	f.allowPending()
	if decision := <-decided; decision != runtime.AllowOnce {
		t.Fatalf("decision = %v", decision)
	}
	if usage := other.Usage(); usage.Running != 1 {
		t.Fatalf("running = %d", usage.Running)
	}

	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	f.wait()
	if usage := other.Usage(); usage.Running != 0 {
		t.Fatalf("running after the cancel = %d", usage.Running)
	}
}

func TestRuntimeRunCommandCanceledWhileWaitingNeverStarts(t *testing.T) {
	store, other := slotStores(t, 1)
	holdSlots(t, other, 1)
	f := startSlotFixture(t, RuntimeClaudeCode, store)
	decided := pendingHeavyApproval(f)
	f.allowPending()
	f.waitForHeavySlotStatus(HeavySlotStatus{Waiting: true, Running: 1, Limit: 1, Position: 1})

	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case decision := <-decided:
		if decision != runtime.Deny {
			t.Fatalf("a canceled command was allowed: %v", decision)
		}
	case <-time.After(time.Second):
	}
}

func TestCodexHeavyCommandIsCountedButNeverWaits(t *testing.T) {
	store, other := slotStores(t, 2)
	f := startSlotFixture(t, RuntimeCodex, store)
	codex := func(item, status string) func(worker.Request) {
		return func(req worker.Request) {
			req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: item, Kind: "exec", Call: "/bin/zsh -lc 'xcodebuild test'",
				Activity: "Running xcodebuild test", Status: status})
		}
	}
	f.do(codex("build", "running"))
	running := holdSlots(t, other, 1)
	waiting := make(chan *heavyslots.Slot, 1)
	go func() {
		slot, err := other.Acquire(t.Context(), nil)
		if err == nil {
			waiting <- slot
		}
	}()
	select {
	case <-waiting:
		t.Fatal("a service-run command did not wait for the counted Codex command")
	case <-time.After(400 * time.Millisecond):
	}

	f.do(codex("test", "running"))
	// Output of a running item keeps it counted.
	f.do(func(req worker.Request) {
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "test", Delta: "Testing…\n"})
	})
	if usage := other.Usage(); usage.Running != 3 {
		t.Fatalf("running = %d, want 3", usage.Running)
	}
	f.waitForHeavySlotStatus(HeavySlotStatus{Running: 3, Limit: 2})

	f.do(codex("build", "completed"))
	f.do(codex("test", "completed"))
	running()
	select {
	case slot := <-waiting:
		slot.Release()
	case <-time.After(2 * time.Second):
		t.Fatal("the waiting command never got the slot the Codex commands freed")
	}
}

func TestCodexCountedCommandEndsWithTheRequest(t *testing.T) {
	store, other := slotStores(t, 2)
	f := startSlotFixture(t, RuntimeCodex, store)
	f.do(func(req worker.Request) {
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "x", Kind: "exec", Call: "xcrun simctl boot A", Status: "running"})
	})
	if usage := other.Usage(); usage.Running != 1 {
		t.Fatalf("running = %d", usage.Running)
	}
	f.end()
	f.wait()
	if usage := other.Usage(); usage.Running != 0 {
		t.Fatalf("running after the request = %d", usage.Running)
	}
}

func (f *silenceFixture) wait() {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 10*time.Second)
	defer cancel()
	if _, err := f.service.WaitStatus(ctx, f.receipt.RequestID); err != nil {
		f.t.Fatal(err)
	}
}

func TestCheckWaitsForASlotAndGetsItsFullTimeLimit(t *testing.T) {
	store, other := slotStores(t, 1)
	releaseOther := holdSlots(t, other, 1)
	script := &checkScript{answers: []sandbox.CommandRun{{Stdout: "ok"}}}
	f := startWithCheck(t, []string{"mvn verify"}, reviewerWith(0), script, func(s *Service) { s.SetHeavySlots(store) })
	f.SetCheckTimeout(50 * time.Millisecond)
	f.writer.reply <- "Implemented."

	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := f.Status(f.receipt.RequestID)
		if err == nil && status.HeavySlot != nil && status.HeavySlot.Waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the check never waited for a slot: %+v", status.HeavySlot)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if activity := f.List().Workers[0].LatestActivity; activity != "Waiting for a heavy-command slot (1 running)" {
		t.Fatalf("activity = %q", activity)
	}
	// The wait lasts longer than the check's own limit.
	time.Sleep(300 * time.Millisecond)
	if got := f.script.commands(); len(got) != 0 {
		t.Fatalf("commands ran while waiting: %v", got)
	}

	releaseOther()
	status := f.wait(f.receipt.RequestID)
	if status.Check == nil || status.Check.Status != checkPassed || status.Check.Commands[0].TimedOut {
		t.Fatalf("check = %+v", status.Check)
	}
	if got := script.calls[0].Timeout; got != 50*time.Millisecond {
		t.Fatalf("the command got a time limit of %s", got)
	}
}

func TestThreeChecksOfOneServiceRunTwoAtATime(t *testing.T) {
	t.Parallel()
	store, other := slotStores(t, 2)
	script := &checkScript{block: make(chan struct{}), entered: make(chan struct{}, 3)}
	repository := initStartupTestRepository(t)
	f := startWithCheckIn(t, t.TempDir(), repository, []string{"xcodebuild test"}, ReviewerOptions{}, script,
		func(s *Service) { s.SetHeavySlots(store) })
	for range 2 {
		if _, err := f.Start(StartInput{Repository: repository, Role: writing, Task: "Implement the answer",
			CheckCommands: []string{"xcodebuild test"}, WorkerOwner: WorkerOwner{OwnerID: "owner"}}); err != nil {
			t.Fatal(err)
		}
		f.turn(f.writer)
	}
	for range 3 {
		f.writer.reply <- "Implemented."
	}

	for range 2 {
		select {
		case <-script.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("two checks did not start")
		}
	}
	select {
	case <-script.entered:
		t.Fatal("a third check ran while two held the slots")
	case <-time.After(500 * time.Millisecond):
	}
	if usage := other.Usage(); usage.Running != 2 {
		t.Fatalf("running = %d", usage.Running)
	}

	script.block <- struct{}{}
	select {
	case <-script.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the third check did not start when one ended")
	}
	close(script.block)
}

func TestCheckCanceledWhileWaitingNeverRuns(t *testing.T) {
	t.Parallel()
	store, other := slotStores(t, 1)
	holdSlots(t, other, 1)
	script := &checkScript{}
	f := startWithCheck(t, []string{"make check"}, reviewerWith(0), script, func(s *Service) { s.SetHeavySlots(store) })
	f.writer.reply <- "Implemented."
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, _ := f.Status(f.receipt.RequestID)
		if status.HeavySlot != nil && status.HeavySlot.Waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the check never waited")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if _, err := f.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	status := f.wait(f.receipt.RequestID)
	if status.Status != canceled || status.Check == nil || status.Check.Status != canceled {
		t.Fatalf("status %q, check %+v", status.Status, status.Check)
	}
	if got := script.commands(); len(got) != 0 {
		t.Fatalf("a canceled check ran %v", got)
	}
	if status.HeavySlot != nil {
		t.Fatalf("heavy slot after the cancel: %+v", status.HeavySlot)
	}
}
