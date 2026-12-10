package heavyslots

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// holderEnv makes the test binary a separate service process that takes one
// slot of the store in the named directory, prints "held" and waits to be
// killed.
const holderEnv = "HEAVYSLOTS_TEST_HOLDER"

func TestMain(m *testing.M) {
	if dir := os.Getenv(holderEnv); dir != "" {
		store, err := Open(dir, func() int { return 2 })
		if err != nil {
			fmt.Println(err)
			os.Exit(2)
		}
		if _, err := store.Acquire(context.Background(), nil); err != nil {
			fmt.Println(err)
			os.Exit(2)
		}
		fmt.Println("held")
		time.Sleep(time.Hour)
	}
	os.Exit(m.Run())
}

func limitOf(n int) func() int { return func() int { return n } }

// slotDir is a slot directory that Open creates private.
func slotDir(t *testing.T) string {
	return filepath.Join(t.TempDir(), "heavy-slots")
}

func openStore(t *testing.T, dir string, limit func() int) *Store {
	t.Helper()
	store, err := Open(dir, limit)
	if err != nil {
		t.Fatal(err)
	}
	store.poll = 10 * time.Millisecond
	return store
}

// startHolder starts another process that holds one slot of dir.
func startHolder(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), holderEnv+"="+dir)
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(output).ReadString('\n')
	if err != nil || line != "held\n" {
		t.Fatalf("holder process: %q, %v", line, err)
	}
	return cmd
}

func acquireAsync(store *Store, ctx context.Context, waits chan<- Wait) <-chan *Slot {
	got := make(chan *Slot, 1)
	go func() {
		slot, err := store.Acquire(ctx, func(w Wait) {
			if waits != nil {
				select {
				case waits <- w:
				default:
				}
			}
		})
		if err != nil {
			close(got)
			return
		}
		got <- slot
	}()
	return got
}

func expectWaiting(t *testing.T, got <-chan *Slot) {
	t.Helper()
	select {
	case slot := <-got:
		t.Fatalf("got a slot while the limit was reached: %v", slot)
	case <-time.After(100 * time.Millisecond):
	}
}

func expectSlot(t *testing.T, got <-chan *Slot, within time.Duration) *Slot {
	t.Helper()
	select {
	case slot, ok := <-got:
		if !ok {
			t.Fatal("the wait ended without a slot")
		}
		return slot
	case <-time.After(within):
		t.Fatalf("no slot within %s", within)
	}
	return nil
}

func TestThirdCommandWaitsUntilOneOfTwoEnds(t *testing.T) {
	store := openStore(t, slotDir(t), limitOf(2))
	first, err := store.Acquire(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Acquire(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	waits := make(chan Wait, 10)
	third := acquireAsync(store, t.Context(), waits)
	expectWaiting(t, third)
	if w := <-waits; w != (Wait{Position: 1, Running: 2, Limit: 2}) {
		t.Fatalf("wait = %+v", w)
	}

	first.Release()
	slot := expectSlot(t, third, time.Second)
	if usage := store.Usage(); usage.Running != 2 {
		t.Fatalf("running = %d", usage.Running)
	}
	slot.Release()
	second.Release()
	if usage := store.Usage(); usage != (Usage{Running: 0, Limit: 2}) {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestLimitHoldsAcrossStoresOfOneDirectory(t *testing.T) {
	dir := slotDir(t)
	stores := []*Store{openStore(t, dir, limitOf(2)), openStore(t, dir, limitOf(2)), openStore(t, dir, limitOf(2))}
	var running, most atomic.Int32
	var wg sync.WaitGroup
	for i := range 9 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slot, err := stores[i%3].Acquire(t.Context(), nil)
			if err != nil {
				t.Error(err)
				return
			}
			now := running.Add(1)
			for {
				seen := most.Load()
				if now <= seen || most.CompareAndSwap(seen, now) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			running.Add(-1)
			slot.Release()
		}()
	}
	wg.Wait()
	if got := most.Load(); got != 2 {
		t.Fatalf("at most %d ran at once, want 2", got)
	}
}

func TestWaitersOfOneStoreGetSlotsInOrder(t *testing.T) {
	store := openStore(t, slotDir(t), limitOf(1))
	held, err := store.Acquire(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	firstWaits, secondWaits := make(chan Wait, 10), make(chan Wait, 10)
	first := acquireAsync(store, t.Context(), firstWaits)
	<-firstWaits
	second := acquireAsync(store, t.Context(), secondWaits)
	if w := <-secondWaits; w.Position != 2 {
		t.Fatalf("second waiter's position = %d", w.Position)
	}

	held.Release()
	slot := expectSlot(t, first, time.Second)
	expectWaiting(t, second)
	slot.Release()
	expectSlot(t, second, time.Second).Release()
}

func TestSlotOfAKilledServiceGoesToAWaiterWithinTwoSeconds(t *testing.T) {
	dir := slotDir(t)
	holders := []*exec.Cmd{startHolder(t, dir), startHolder(t, dir)}
	store, err := Open(dir, limitOf(2))
	if err != nil {
		t.Fatal(err)
	}
	waiting := acquireAsync(store, t.Context(), nil)
	expectWaiting(t, waiting)

	if err := holders[0].Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	expectSlot(t, waiting, 2*time.Second).Release()
}

func TestCanceledWaitNeverGetsASlotAndLeavesTheQueue(t *testing.T) {
	store := openStore(t, slotDir(t), limitOf(1))
	held, err := store.Acquire(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	waits := make(chan Wait, 10)
	canceled := acquireAsync(store, ctx, waits)
	<-waits
	laterWaits := make(chan Wait, 10)
	later := acquireAsync(store, t.Context(), laterWaits)
	<-laterWaits

	cancel()
	if _, ok := <-canceled; ok {
		t.Fatal("a canceled wait got a slot")
	}
	held.Release()
	expectSlot(t, later, time.Second).Release()
}

func TestCanceledWaitReturnsTheContextError(t *testing.T) {
	store := openStore(t, slotDir(t), limitOf(1))
	held, _ := store.Acquire(t.Context(), nil)
	defer held.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := store.Acquire(ctx, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestCountedCommandOccupiesAPlaceButNeverWaits(t *testing.T) {
	store := openStore(t, slotDir(t), limitOf(2))
	other := openStore(t, store.dir, limitOf(2))
	counted, err := store.Count()
	if err != nil {
		t.Fatal(err)
	}
	running, err := other.Acquire(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting := acquireAsync(other, t.Context(), nil)
	expectWaiting(t, waiting)

	// All places are taken, and a counted command still starts.
	extra, err := store.Count()
	if err != nil {
		t.Fatal(err)
	}
	if usage := other.Usage(); usage.Running != 3 {
		t.Fatalf("running = %d, want 3", usage.Running)
	}

	counted.Release()
	extra.Release()
	expectSlot(t, waiting, time.Second).Release()
	running.Release()
}

func TestChangedLimitAppliesToTheNextRequestAndStopsNothing(t *testing.T) {
	var limit atomic.Int32
	limit.Store(2)
	store := openStore(t, slotDir(t), func() int { return int(limit.Load()) })
	first, _ := store.Acquire(t.Context(), nil)
	second, _ := store.Acquire(t.Context(), nil)

	limit.Store(1)
	waiting := acquireAsync(store, t.Context(), nil)
	expectWaiting(t, waiting)
	if usage := store.Usage(); usage != (Usage{Running: 2, Limit: 1}) {
		t.Fatalf("usage = %+v", usage)
	}
	first.Release()
	expectWaiting(t, waiting)
	second.Release()
	third := expectSlot(t, waiting, time.Second)

	limit.Store(3)
	fourth, err := store.Acquire(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	third.Release()
	fourth.Release()
}

func TestLimitOutsideTheRangeFallsBackToTheDefault(t *testing.T) {
	for _, value := range []int{0, -1, 9} {
		store := openStore(t, slotDir(t), limitOf(value))
		if got := store.Usage().Limit; got != DefaultLimit {
			t.Errorf("limit %d: store uses %d", value, got)
		}
	}
}

func TestReleaseTwiceFreesOnePlace(t *testing.T) {
	store := openStore(t, slotDir(t), limitOf(2))
	first, _ := store.Acquire(t.Context(), nil)
	second, _ := store.Acquire(t.Context(), nil)
	first.Release()
	first.Release()
	if got := store.Usage().Running; got != 1 {
		t.Fatalf("running = %d", got)
	}
	second.Release()
}
