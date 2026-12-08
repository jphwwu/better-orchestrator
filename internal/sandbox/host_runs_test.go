package sandbox

import (
	"context"
	"testing"
	"time"
)

func TestHostRunsGoCancelsAReplacedRun(t *testing.T) {
	var runs HostRuns
	first := make(chan context.Context, 1)
	runs.Go(t.Context(), "request", func(ctx context.Context, _ func() bool) {
		first <- ctx
		<-ctx.Done()
	})
	firstContext := <-first

	runs.Go(t.Context(), "request", func(ctx context.Context, _ func() bool) { <-ctx.Done() })

	select {
	case <-firstContext.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the replaced run was orphaned and keeps running")
	}

	runs.CancelAll()
	runs.Wait()
}

func TestHostRunsFinishOfAReplacedRunLeavesTheNewRunAlone(t *testing.T) {
	var runs HostRuns
	firstFinish := make(chan func() bool, 1)
	runs.Go(t.Context(), "request", func(_ context.Context, finish func() bool) {
		firstFinish <- finish
	})
	finishFirst := <-firstFinish

	second := make(chan context.Context, 1)
	secondFinish := make(chan func() bool, 1)
	runs.Go(t.Context(), "request", func(ctx context.Context, finish func() bool) {
		second <- ctx
		secondFinish <- finish
	})
	secondContext := <-second
	finishSecond := <-secondFinish

	if finishFirst() {
		t.Error("the replaced run's outcome still counts")
	}
	if err := secondContext.Err(); err != nil {
		t.Fatalf("finishing the replaced run ended the new run: %v", err)
	}
	if !finishSecond() {
		t.Error("the new run's outcome no longer counts")
	}

	runs.Wait()
}
