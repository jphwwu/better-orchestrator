package core

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// refreshingCodex is a Codex backend that counts the re-reads asked of its
// open session. Without an open session it says so and reads nothing.
type refreshingCodex struct {
	worker.Backend
	open  atomic.Bool
	reads atomic.Int32
}

func (b *refreshingCodex) RefreshPlanLimits() bool {
	if !b.open.Load() {
		return false
	}
	b.reads.Add(1)

	return true
}

func serviceWithRefreshingCodex(t *testing.T) (*Service, *refreshingCodex) {
	t.Helper()
	service := quotaService(t, t.TempDir())
	backend := &refreshingCodex{}
	service.backends.Register(worker.Codex, backend)

	return service, backend
}

func waitForReads(t *testing.T, backend *refreshingCodex, want int32) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for backend.reads.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("reads = %d, want at least %d", backend.reads.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestOpenCodexSessionIsReadAgainEveryInterval(t *testing.T) {
	service, backend := serviceWithRefreshingCodex(t)
	backend.open.Store(true)

	service.StartPlanLimitRefresh(10 * time.Millisecond)

	waitForReads(t, backend, 3)
}

func TestNoCodexReadWithoutAnOpenSession(t *testing.T) {
	service, backend := serviceWithRefreshingCodex(t)

	service.StartPlanLimitRefresh(5 * time.Millisecond)
	time.Sleep(100 * time.Millisecond)

	if reads := backend.reads.Load(); reads != 0 {
		t.Fatalf("reads = %d with no open Codex session, want none", reads)
	}
}

func TestPlanLimitRefreshOffReadsNothing(t *testing.T) {
	service, backend := serviceWithRefreshingCodex(t)
	backend.open.Store(true)

	service.StartPlanLimitRefresh(0)
	time.Sleep(50 * time.Millisecond)

	if reads := backend.reads.Load(); reads != 0 {
		t.Fatalf("reads = %d with the refresh off", reads)
	}
}

func TestPlanLimitRefreshStopsWithTheService(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	backend := &refreshingCodex{}
	backend.open.Store(true)
	service.backends.Register(worker.Codex, backend)
	service.StartPlanLimitRefresh(5 * time.Millisecond)
	waitForReads(t, backend, 1)

	cancel()
	service.WaitForShutdown()
	reads := backend.reads.Load()
	time.Sleep(50 * time.Millisecond)

	if backend.reads.Load() != reads {
		t.Fatal("the refresh went on after the service stopped")
	}
}

// A re-read of Codex that follows the open session must change the values the
// report shows: the answer is a fresh read, not a late initial one.
func TestFreshCodexReadReplacesTheValuesOfAnEarlierRead(t *testing.T) {
	t.Parallel()
	service := quotaService(t, t.TempDir())
	service.recordPlanLimits(codexLimits(30, 2*time.Hour), false)
	service.now = func() time.Time { return quotaClock.Add(6 * time.Minute) }

	service.recordPlanLimits(codexLimits(45, 2*time.Hour), false)

	primary := limitOf(t, sourceOf(t, reportOf(t, service), "codex"), "primary")
	if primary.UsedPercent == nil || *primary.UsedPercent != 45 || !primary.ReadAt.Equal(quotaClock.Add(6*time.Minute)) {
		t.Errorf("primary = %+v", primary)
	}
}
