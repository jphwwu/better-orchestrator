package core

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// stallLimit keeps the tests fast; the service defaults to ten minutes.
const stallLimit = 80 * time.Millisecond

const stallOwner = "conversation-stall"

// startStallFixture starts one worker of stallOwner with the given stall
// limit and silence threshold.
func startStallFixture(t *testing.T, limit, threshold time.Duration) *silenceFixture {
	t.Helper()
	backend := silenceBackend{script: make(chan func(worker.Request))}
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.SetSilenceThreshold(threshold)
	service.SetStallLimit(limit)
	service.backends.Register(worker.Runtime(RuntimeCodex), backend)
	f := &silenceFixture{t: t, service: service, script: backend.script}
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})
	// A failed test ends the request before the service stops.
	t.Cleanup(f.end)

	f.receipt, err = service.Start(StartInput{Repository: initStartupTestRepository(t), Runtime: RuntimeCodex, Task: "Review the code.",
		WorkerOwner: WorkerOwner{OwnerID: stallOwner}})
	if err != nil {
		t.Fatal(err)
	}

	return f
}

// end ends the fixture's request once.
func (f *silenceFixture) end() {
	f.endOnce.Do(func() { close(f.script) })
}

func (f *silenceFixture) stall() *Stall {
	f.t.Helper()
	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil {
		f.t.Fatal(err)
	}
	return status.Stalled
}

func (f *silenceFixture) waitForStall(want bool) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if (f.stall() != nil) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatalf("stalled = %+v, want stalled %v", f.stall(), want)
}

func (f *silenceFixture) listedStall() *Stall {
	for _, listed := range f.service.ListWorkers(stallOwner, false).Workers {
		if listed.ID == f.receipt.WorkerID {
			return listed.Stalled
		}
	}
	return nil
}

func (f *silenceFixture) waitWithStalls(ctx context.Context, stall *time.Duration) (RequestStatus, error) {
	return f.service.WaitRequests(ctx, []string{f.receipt.RequestID}, stallOwner, false, WaitOptions{Stalls: true, Stall: stall})
}

func TestRequestStallsAfterTheLimitAndRecoversOnTheNextEvent(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	f.do(func(req worker.Request) { req.PromptSent() })

	// A reasoning chunk before the limit starts the clock again.
	time.Sleep(stallLimit / 2)
	f.do(func(req worker.Request) { req.ObserveEvent() })
	time.Sleep(stallLimit / 2)
	if stall := f.stall(); stall != nil {
		t.Fatalf("stalled %+v although the runtime sent an event before the limit", stall)
	}

	f.waitForStall(true)
	status, _ := f.service.Status(f.receipt.RequestID)
	if status.Status != working || status.Stalled.LimitSeconds != 0 || status.Stalled.Since.IsZero() {
		t.Fatalf("status %q with %+v, want working with a stall", status.Status, status.Stalled)
	}
	if listed := f.listedStall(); listed == nil {
		t.Fatal("list_workers shows no stall")
	}
	if snapshot := f.service.Snapshot(); snapshot.Workers[0].Stalled == nil {
		t.Fatal("the TUI snapshot shows no stall")
	}

	f.do(func(req worker.Request) { req.ObserveEvent() })
	if stall := f.stall(); stall != nil {
		t.Fatalf("still stalled after an event: %+v", stall)
	}
	f.end()
}

func TestStallWorksWithoutTheSilenceDisplayAndBelowItsThreshold(t *testing.T) {
	for name, threshold := range map[string]time.Duration{"display off": 0, "threshold above the limit": time.Hour} {
		t.Run(name, func(t *testing.T) {
			f := startStallFixture(t, stallLimit, threshold)
			f.do(func(req worker.Request) { req.PromptSent() })
			f.waitForStall(true)
			if isSilence(f.activity()) {
				t.Fatalf("the silence display shows %q", f.activity())
			}
			f.end()
		})
	}
}

func TestStallLimitZeroTurnsStallsOff(t *testing.T) {
	f := startStallFixture(t, 0, 0)
	f.do(func(req worker.Request) { req.PromptSent() })
	time.Sleep(5 * stallLimit)
	if stall := f.stall(); stall != nil {
		t.Fatalf("stalled %+v with the limit off", stall)
	}
	f.end()
}

func TestWorkerStallLimitOverridesTheServiceLimit(t *testing.T) {
	f := startStallFixture(t, time.Hour, 0)
	f.service.mu.Lock()
	seconds := 0
	f.service.workers[0].worker.StallAfterSeconds = &seconds
	f.service.mu.Unlock()
	f.do(func(req worker.Request) { req.PromptSent() })
	time.Sleep(3 * stallLimit)
	if stall := f.stall(); stall != nil {
		t.Fatalf("stalled %+v with the worker's limit off", stall)
	}
	f.end()
}

func TestPendingApprovalOrRunningCommandNeverStalls(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	decided := make(chan runtime.Decision, 1)
	f.do(func(req worker.Request) {
		req.PromptSent()
		req.Approvals.Pending("server-1", runtime.Operation{ItemID: "call", Kind: "command", Command: "git push", Purpose: "test", Rights: "once"},
			func(decision runtime.Decision) error { decided <- decision; return nil })
	})
	time.Sleep(4 * stallLimit)
	status, _ := f.service.Status(f.receipt.RequestID)
	if status.Stalled != nil || len(status.Approvals) != 1 {
		t.Fatalf("stall %+v while the approval waits", status.Stalled)
	}

	if err := f.service.DecideApproval(status.Approvals[0].ID, DecisionAllow); err != nil {
		t.Fatal(err)
	}
	<-decided
	decidedAt := time.Now()

	// The full limit runs again from the decision.
	f.waitForStall(true)
	if elapsed := time.Since(decidedAt); elapsed < stallLimit*3/4 {
		t.Fatalf("stalled %v after the decision, before the limit", elapsed)
	}

	f.do(func(req worker.Request) {
		req.ObserveEvent()
		req.ObserveTool(runtime.ToolUpdate{TurnID: "turn", ItemID: "cmd", Kind: "exec", Call: "sleep 600", Activity: "Running sleep 600", Status: "running"})
	})
	time.Sleep(4 * stallLimit)
	if stall := f.stall(); stall != nil {
		t.Fatalf("stalled %+v while a command runs", stall)
	}
	f.end()
}

func TestWaitReturnsEachStallEpisodeOncePerConversation(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	f.do(func(req worker.Request) { req.PromptSent() })

	// Two waits that block when the request stalls both return it.
	var group sync.WaitGroup
	results := make([]RequestStatus, 2)
	for i := range results {
		group.Go(func() {
			status, err := f.waitWithStalls(t.Context(), nil)
			if err != nil {
				t.Error(err)
			}
			results[i] = status
		})
	}
	group.Wait()
	for _, result := range results {
		if result.Stalled == nil || result.Status != working {
			t.Fatalf("wait returned %q with stall %+v", result.Status, result.Stalled)
		}
	}
	if status, _ := f.service.Status(f.receipt.RequestID); status.ResultRead {
		t.Fatal("a stall return marked the result read")
	}

	// A wait that starts after the return blocks.
	ctx, cancel := context.WithTimeout(t.Context(), 4*stallLimit)
	defer cancel()
	if status, err := f.waitWithStalls(ctx, nil); err == nil {
		t.Fatalf("a later wait returned the same stall again: %+v", status.Stalled)
	}

	// A new episode returns again.
	f.do(func(req worker.Request) { req.ObserveEvent() })
	status, err := f.waitWithStalls(t.Context(), nil)
	if err != nil || status.Stalled == nil {
		t.Fatalf("wait after a new silence = %+v, %v", status.Stalled, err)
	}

	// The final result is still delivered once.
	f.end()
	final, err := f.waitWithStalls(t.Context(), nil)
	if err != nil || final.Status != completed {
		t.Fatalf("final wait = %q, %v", final.Status, err)
	}
}

func TestWaitStallOverridesTheLimitForOneWait(t *testing.T) {
	f := startStallFixture(t, time.Hour, 0)
	f.do(func(req worker.Request) { req.PromptSent() })

	shorter := stallLimit
	started := time.Now()
	status, err := f.waitWithStalls(t.Context(), &shorter)
	if err != nil || status.Stalled == nil || time.Since(started) < shorter/2 {
		t.Fatalf("wait --stall returned %+v, %v after %v", status.Stalled, err, time.Since(started))
	}
	if f.stall() != nil {
		t.Fatal("a wait's own limit changed the request's status")
	}

	off := time.Duration(0)
	ctx, cancel := context.WithTimeout(t.Context(), 4*stallLimit)
	defer cancel()
	f.do(func(req worker.Request) { req.ObserveEvent() })
	if status, err := f.waitWithStalls(ctx, &off); err == nil {
		t.Fatalf("wait --stall 0 returned a stall: %+v", status.Stalled)
	}
	f.end()
}

func TestWaitWithoutStallsKeepsWaiting(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	f.do(func(req worker.Request) { req.PromptSent() })
	f.waitForStall(true)

	ctx, cancel := context.WithTimeout(t.Context(), 3*stallLimit)
	defer cancel()
	if status, err := f.service.WaitCoordinatorStatus(ctx, f.receipt.RequestID, stallOwner, false); err == nil {
		t.Fatalf("a wait of an older client returned %q", status.Status)
	}
	f.end()
}

func TestWaitAnyReturnsStalledRequestsOnce(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	f.do(func(req worker.Request) { req.PromptSent() })

	results, err := f.service.WaitAnyEvents(t.Context(), stallOwner)
	if err != nil || len(results) != 1 || results[0].Stalled == nil || results[0].Status != working {
		t.Fatalf("wait --any = %+v, %v", results, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*stallLimit)
	defer cancel()
	if results, err := f.service.WaitAnyEvents(ctx, stallOwner); err == nil {
		t.Fatalf("wait --any returned the same stall again: %+v", results)
	}

	// An older client's wait --any does not see the stall.
	ctx, cancel = context.WithTimeout(t.Context(), 3*stallLimit)
	defer cancel()
	f.do(func(req worker.Request) { req.ObserveEvent() })
	if results, err := f.service.WaitAnyCoordinatorStatus(ctx, stallOwner); err == nil {
		t.Fatalf("an older wait --any returned %+v", results)
	}
	f.end()
}

func TestStallNotifiesOncePerEpisode(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	var mu sync.Mutex
	var kinds []AttentionKind
	f.service.SetWorkerAttentionNotifier(func(event WorkerAttention) {
		mu.Lock()
		defer mu.Unlock()
		kinds = append(kinds, event.Kind)
	})
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(kinds)
	}

	f.do(func(req worker.Request) { req.PromptSent() })
	f.waitForStall(true)
	time.Sleep(4 * stallLimit)
	if got := count(); got != 1 {
		t.Fatalf("%d notifications during one stall, want 1", got)
	}

	f.do(func(req worker.Request) { req.ObserveEvent() })
	f.waitForStall(true)
	deadline := time.Now().Add(time.Second)
	for count() != 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := count(); got != 2 || kinds[1] != AttentionStalled {
		t.Fatalf("notifications %v after a second stall", kinds)
	}
	f.end()
}

func TestFinishedOrCanceledRequestIsNeverStalled(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	f.do(func(req worker.Request) { req.PromptSent() })
	f.waitForStall(true)

	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	status, err := f.waitWithStalls(t.Context(), nil)
	if err != nil || status.Status != canceled || status.Stalled != nil {
		t.Fatalf("canceled request = %q with stall %+v, %v", status.Status, status.Stalled, err)
	}
	if listed := f.listedStall(); listed != nil {
		t.Fatalf("list shows a stall after the cancel: %+v", listed)
	}
}

func TestOnlyATUIThatKnowsStallsIsAskedToNotifyThem(t *testing.T) {
	f := startStallFixture(t, stallLimit, 0)
	notified := make(chan WorkerAttention, 4)
	f.service.SetWorkerAttentionNotifier(func(event WorkerAttention) { notified <- event })
	older, stopOlder := f.service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true})
	defer stopOlder()
	f.do(func(req worker.Request) { req.PromptSent() })

	// An older TUI hears nothing, so the service shows the notification.
	select {
	case event := <-notified:
		if event.Kind != AttentionStalled || event.ShownByTUI {
			t.Fatalf("service notification = %+v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nobody notified the stall")
	}
	select {
	case event := <-older:
		t.Fatalf("an older TUI got %+v", event)
	default:
	}

	newer, stopNewer := f.service.WatchAttention(AttentionWatchOptions{ClaimNotifications: true, Kinds: []AttentionKind{AttentionStalled}})
	defer stopNewer()
	f.do(func(req worker.Request) { req.ObserveEvent() })
	select {
	case event := <-newer:
		if event.Kind != AttentionStalled || !event.Notify || !f.service.ClaimAttention(event.ID) {
			t.Fatalf("a TUI that knows stalls got %+v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the TUI that knows stalls heard nothing")
	}
	f.end()
}
