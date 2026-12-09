package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestCloseOwnedWorkerWaitsForCancellationToFinish(t *testing.T) {
	calls := 0
	closeFn := func(context.Context, string) (core.CloseResult, error) {
		calls++
		if calls < 3 {
			return core.CloseResult{}, core.CancelingRefusal("worker is still canceling its work")
		}
		return core.CloseResult{WorkerID: "w"}, nil
	}

	result, err := closeOwnedWorker(t.Context(), closeFn, "w", true, time.Second, time.Millisecond)
	if err != nil || result.WorkerID != "w" || calls != 3 {
		t.Fatalf("result %+v, err %v after %d calls", result, err, calls)
	}
}

func TestCloseOwnedWorkerWaitsWhileARestartHandsTheWorkerOver(t *testing.T) {
	calls := 0
	closeFn := func(context.Context, string) (core.CloseResult, error) {
		calls++
		if calls < 3 {
			return core.CloseResult{}, core.RestartingRefusal("a restart is handing this worker's request to a new worker; wait for it")
		}
		return core.CloseResult{WorkerID: "w"}, nil
	}

	result, err := closeOwnedWorker(t.Context(), closeFn, "w", true, time.Second, time.Millisecond)
	if err != nil || result.WorkerID != "w" || calls != 3 {
		t.Fatalf("result %+v, err %v after %d calls", result, err, calls)
	}
}

func TestCloseOwnedWorkerGivesUpOnARestartAfterTheLimit(t *testing.T) {
	closeFn := func(context.Context, string) (core.CloseResult, error) {
		return core.CloseResult{}, core.RestartingRefusal("a restart is handing this worker's request to a new worker; wait for it")
	}

	_, err := closeOwnedWorker(t.Context(), closeFn, "w", true, 20*time.Millisecond, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "a restart is still handing worker w over after 0 seconds; try again later") {
		t.Fatalf("err = %v", err)
	}
}

func TestCloseOwnedWorkerWithoutWaitReturnsTheRefusalAtOnce(t *testing.T) {
	calls := 0
	closeFn := func(context.Context, string) (core.CloseResult, error) {
		calls++
		return core.CloseResult{}, core.CancelingRefusal("worker is still canceling its work")
	}

	if _, err := closeOwnedWorker(t.Context(), closeFn, "w", false, time.Second, time.Millisecond); !core.IsWorkerCanceling(err) || calls != 1 {
		t.Fatalf("err %v after %d calls", err, calls)
	}
}

func TestCloseOwnedWorkerGivesUpAfterTheLimit(t *testing.T) {
	closeFn := func(context.Context, string) (core.CloseResult, error) {
		return core.CloseResult{}, core.CancelingRefusal("worker is still canceling its work")
	}

	_, err := closeOwnedWorker(t.Context(), closeFn, "w", true, 20*time.Millisecond, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "still canceling after 0 seconds; try again later") || strings.Contains(err.Error(), "--wait") {
		t.Fatalf("err = %v", err)
	}
}

func TestCloseOwnedWorkerStopsWhenTheWorkerBecameBusy(t *testing.T) {
	calls := 0
	busy := core.ErrWorkerCloseRefused
	closeFn := func(context.Context, string) (core.CloseResult, error) {
		calls++
		if calls == 1 {
			return core.CloseResult{}, core.CancelingRefusal("worker is still canceling its work")
		}
		return core.CloseResult{}, errors.Join(busy, errors.New("worker has an active request"))
	}

	_, err := closeOwnedWorker(t.Context(), closeFn, "w", true, time.Second, time.Millisecond)
	if !errors.Is(err, core.ErrWorkerCloseRefused) || core.IsWorkerCanceling(err) || calls != 2 {
		t.Fatalf("err %v after %d calls", err, calls)
	}
}
