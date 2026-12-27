package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// heldReadFixture is a finished, checked writer whose worktree a test can put
// on hold with an unconfirmed process. sweeps counts the attempts to settle it.
type heldReadFixture struct {
	*checkFixture
	id        string
	sweeps    atomic.Int32
	confirmed atomic.Bool
}

func newHeldReadFixture(t *testing.T) *heldReadFixture {
	t.Helper()
	f := &heldReadFixture{checkFixture: startWithCheck(t, []string{"make verify"}, ReviewerOptions{}, nil)}
	f.writer.reply <- "Done."
	f.id = f.receipt.RequestID
	f.wait(f.id)
	if got := inspectChanges(t, f.Service, f.id, false); !got.Acceptance.Ready {
		t.Fatalf("clean checked checkout: %+v", got.Acceptance)
	}
	return f
}

func (f *heldReadFixture) run() *workerRun {
	f.T.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	run, err := f.workerLocked(f.receipt.WorkerID)
	if err != nil {
		f.T.Fatal(err)
	}
	return run
}

func (f *heldReadFixture) hold() {
	f.T.Helper()
	run := f.run()
	f.mu.Lock()
	defer f.mu.Unlock()
	run.addLeftoversLocked(func(context.Context) error {
		f.sweeps.Add(1)
		if !f.confirmed.Load() {
			return errors.New("unknown process ownership")
		}
		return nil
	})
}

func (f *heldReadFixture) settle() error {
	f.confirmed.Store(true)
	return f.settleWorktree(f.T.Context(), f.run(), nil)
}

// gitGate stops every inspection at its first look at the checkout, until the
// test releases it. The settlement does not look at the checkout this way.
type gitGate struct {
	t    *testing.T
	base string
}

func gateGit(t *testing.T) gitGate {
	t.Helper()
	calls := interceptGit(t, `case "$*" in *--absolute-git-dir*)
	if [ -e "$CALLS.gate" ]; then
		: > "$CALLS.entered.$$"
		while [ ! -e "$CALLS.release" ]; do sleep 0.02; done
	fi ;;
esac`)
	gate := gitGate{t: t, base: calls}
	gate.write("gate")
	t.Cleanup(gate.release)
	return gate
}

func (g gitGate) write(suffix string) {
	if err := os.WriteFile(g.base+"."+suffix, nil, 0600); err != nil {
		g.t.Error(err)
	}
}

func (g gitGate) release() { g.write("release") }

func (g gitGate) awaitReaders(count int) {
	g.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		entered, err := filepath.Glob(g.base + ".entered.*")
		if err != nil {
			g.t.Fatal(err)
		}
		if len(entered) >= count {
			return
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("%d of %d readers reached the checkout", len(entered), count)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// heldAnswer is what one reader was told. ready is only set by the reader that
// gives an acceptance decision.
type heldAnswer struct {
	reader   string
	recovery *WorktreeRecovery
	ready    bool
}

func (f *heldReadFixture) readers() []func(context.Context) (heldAnswer, error) {
	return []func(context.Context) (heldAnswer, error){
		func(ctx context.Context) (heldAnswer, error) {
			got, err := f.InspectRequestStatus(ctx, f.id)
			if err == nil && got.AckID != "" {
				err = errors.New("the status read issued a confirmation")
			}
			return heldAnswer{reader: "status", recovery: got.WorktreeRecovery}, err
		},
		func(ctx context.Context) (heldAnswer, error) {
			got, err := f.InspectRequestChanges(ctx, f.id, false)
			return heldAnswer{reader: "changes", recovery: got.Worktree.Recovery, ready: got.Acceptance.Ready}, err
		},
		func(ctx context.Context) (heldAnswer, error) {
			got, err := f.ReviewWorktreeChanges(ctx, f.receipt.WorkerID)
			return heldAnswer{reader: "F10 review", recovery: got.Recovery}, err
		},
	}
}

// readDuring starts all readers, holds them at the checkout while change runs,
// and returns what each was told.
func (f *heldReadFixture) readDuring(gate gitGate, change func()) []heldAnswer {
	f.T.Helper()
	readers := f.readers()
	answers := make([]heldAnswer, len(readers))
	failures := make([]error, len(readers))
	var done sync.WaitGroup
	for i, read := range readers {
		done.Go(func() { answers[i], failures[i] = read(f.T.Context()) })
	}
	gate.awaitReaders(len(readers))
	change()
	gate.release()
	done.Wait()
	for _, err := range failures {
		if err != nil {
			f.T.Fatal(err)
		}
	}
	return answers
}

func assertHeldAnswers(t *testing.T, answers []heldAnswer, suffix string) {
	t.Helper()
	for _, a := range answers {
		if a.recovery == nil || !strings.HasSuffix(a.recovery.Hold, suffix) || a.recovery.Hold == "" ||
			a.recovery.NextAction != inspectHeldWorktree || a.ready {
			t.Errorf("%s reader: ready %v, recovery %+v; want a hold%s", a.reader, a.ready, a.recovery, suffix)
		}
	}
}

func TestReadersThatSpanASettlementStillReportTheHold(t *testing.T) {
	f := newHeldReadFixture(t)
	f.hold()
	gate := gateGit(t)

	answers := f.readDuring(gate, func() {
		if err := f.settle(); err != nil {
			t.Error(err)
		}
	})

	assertHeldAnswers(t, answers, " at the start of inspection")
	if fresh := inspectChanges(t, f.Service, f.id, false); fresh.Worktree.Recovery.Hold != "" || !fresh.Acceptance.Ready {
		t.Fatalf("evidence after settlement: %+v %+v", fresh.Acceptance, fresh.Worktree.Recovery)
	}
}

func TestReadersSeeAHoldThatArisesWhileTheyInspect(t *testing.T) {
	f := newHeldReadFixture(t)
	gate := gateGit(t)

	answers := f.readDuring(gate, f.hold)

	assertHeldAnswers(t, answers, "")
	if f.sweeps.Load() != 0 {
		t.Fatal("reading evidence called settlement")
	}
}

func TestAbortedReaderLeavesTheHoldAndTheCheckout(t *testing.T) {
	f := newHeldReadFixture(t)
	f.hold()
	f.mu.Lock()
	tree := f.recoveryWorkerLocked(f.receipt.WorkerID).Worktree
	f.mu.Unlock()
	head := gitFixture(t, tree.Path, "rev-parse", "HEAD")
	gate := gateGit(t)

	ctx, abort := context.WithCancel(t.Context())
	aborted := make(chan RequestChanges, 1)
	go func() {
		got, err := f.InspectRequestChanges(ctx, f.id, false)
		if err != nil {
			t.Error(err)
		}
		aborted <- got
	}()
	gate.awaitReaders(1)
	abort()
	got := <-aborted
	gate.release()

	if got.Acceptance.Ready || got.Worktree.Recovery == nil || got.Worktree.Recovery.Hold == "" {
		t.Fatalf("aborted reader: %+v %+v", got.Acceptance, got.Worktree.Recovery)
	}
	if locks, err := filepath.Glob(filepath.Join(tree.GitDir, "*.lock")); err != nil || len(locks) != 0 {
		t.Fatalf("aborted reader left %v, %v", locks, err)
	}
	if status := gitFixture(t, tree.Path, "status", "--porcelain"); status != "" ||
		gitFixture(t, tree.Path, "rev-parse", "HEAD") != head || f.sweeps.Load() != 0 {
		t.Fatalf("aborted reader changed the checkout or settled it: %q, %d sweeps", status, f.sweeps.Load())
	}
	next := inspectChanges(t, f.Service, f.id, false)
	if next.Worktree.Recovery.Hold == "" || next.Acceptance.Ready {
		t.Fatalf("next reader: %+v %+v", next.Acceptance, next.Worktree.Recovery)
	}
}

func TestConcurrentReadersAndSettlersAgreeOnTheHold(t *testing.T) {
	f := newHeldReadFixture(t)
	f.hold()
	run := f.run()

	var work sync.WaitGroup
	for _, read := range f.readers() {
		for range 2 {
			work.Go(func() {
				answer, err := read(t.Context())
				if err != nil {
					t.Error(err)
					return
				}
				assertHeldAnswers(t, []heldAnswer{answer}, "")
				if w := f.Snapshot().Workers[0]; w.WorktreeHold == "" {
					t.Error("snapshot lost the hold")
				}
			})
		}
	}
	for range 2 {
		work.Go(func() {
			if err := f.settleWorktree(t.Context(), run, nil); err == nil {
				t.Error("an unconfirmed process was settled")
			}
		})
	}
	work.Wait()

	// Two callers that settle at once end what is left only once.
	f.confirmed.Store(true)
	before := f.sweeps.Load()
	for range 2 {
		work.Go(func() {
			if err := f.settleWorktree(t.Context(), run, nil); err != nil {
				t.Error(err)
			}
		})
	}
	work.Wait()

	if got := f.sweeps.Load() - before; got != 1 {
		t.Fatalf("%d settlements ran, want 1", got)
	}
	if fresh := inspectChanges(t, f.Service, f.id, false); fresh.Worktree.Recovery.Hold != "" || !fresh.Acceptance.Ready ||
		f.Snapshot().Workers[0].WorktreeHold != "" {
		t.Fatalf("after settlement: %+v %+v", fresh.Acceptance, fresh.Worktree.Recovery)
	}
}
