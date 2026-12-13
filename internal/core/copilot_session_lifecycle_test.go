package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type observedCopilotBackend struct {
	copilot.Backend
	dispatched func(worker.Session, *worker.Request)
	deleted    func()
}

func (b observedCopilotBackend) Run(session worker.Session, req worker.Request) (worker.Session, string, error) {
	if b.dispatched != nil {
		b.dispatched(session, &req)
	}
	return b.Backend.Run(session, req)
}

func (b observedCopilotBackend) DeleteStoredSessions(ctx context.Context, d worker.Descriptor, checkout string, ids []string) []string {
	if b.deleted != nil {
		b.deleted()
	}
	return b.Backend.DeleteStoredSessions(ctx, d, checkout, ids)
}

func (f *copilotFixture) endIdleProcess(t *testing.T, workerID string) {
	t.Helper()
	home := f.home(workerID)
	data, err := os.ReadFile(filepath.Join(home, copilottest.PIDsFile))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("expected one fake Copilot PID, got %q", data)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("Copilot process cleanup did not finish: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSpentCopilotSessionHomeIsRemovedOnCloseAndKeptOnShutdown(t *testing.T) {
	for _, action := range []string{"close", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			f := newCopilotFixture(t)
			deleted := false
			f.service.backends.Register(worker.Runtime(RuntimeCopilot), observedCopilotBackend{
				Backend: f.service.copilotBackend(), deleted: func() { deleted = true },
			})
			receipt := f.start(t, "gpt-6.2-sol", "Read the code.")
			if result := f.wait(t, receipt.RequestID); result.Status != completed {
				t.Fatalf("first request = %s: %s", result.Status, result.Error)
			}
			f.endIdleProcess(t, receipt.WorkerID)

			if action == "close" {
				if err := f.service.CloseWorker(t.Context(), receipt.WorkerID); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(f.home(receipt.WorkerID)); !errors.Is(err, os.ErrNotExist) || !deleted {
					t.Fatalf("after close the home stat is %v, backend deletion called = %t", err, deleted)
				}
			} else {
				f.stop()
				f.service.WaitForShutdown()
				if _, err := os.Stat(f.home(receipt.WorkerID)); err != nil || deleted {
					t.Fatalf("after shutdown the home stat is %v, backend deletion called = %t", err, deleted)
				}
			}
			if starts := f.starts(t); starts != 1 {
				t.Errorf("fake started %d times, want one", starts)
			}
		})
	}
}

func TestCopilotModelRetryDropsSpentSessionWithoutAnExitNote(t *testing.T) {
	f := newCopilotFixture(t)
	const model = "claude-opus-5.5"
	var gotSession worker.Session
	var activities []string
	f.service.backends.Register(worker.Runtime(RuntimeCopilot), observedCopilotBackend{
		Backend: f.service.copilotBackend(),
		dispatched: func(session worker.Session, req *worker.Request) {
			if req.Descriptor.Model == model {
				gotSession = session
				observe := req.ObserveTool
				req.ObserveTool = func(update runtime.ToolUpdate) {
					activities = append(activities, update.Activity)
					observe(update)
				}
			}
		},
	})
	receipt := f.start(t, "gpt-6.2-sol", copilottest.SessionErrorTask)
	if result := f.wait(t, receipt.RequestID); result.Status != failed {
		t.Fatalf("first request = %s: %s", result.Status, result.Error)
	}
	f.endIdleProcess(t, receipt.WorkerID)

	retry, err := f.service.RestartWithModel(t.Context(), receipt.WorkerID, codex.ModelSettings{Model: model})
	if err != nil {
		t.Fatal(err)
	}
	if result := f.wait(t, retry.RequestID); result.Status != failed || result.EffectiveModel != model {
		t.Fatalf("retried request = %s on %q: %s", result.Status, result.EffectiveModel, result.Error)
	}
	if gotSession != nil || strings.Contains(strings.Join(activities, "\n"), "earlier Copilot CLI process ended") {
		t.Errorf("the forced reopen received session %T with activities %q", gotSession, activities)
	}
}

func TestCopilotFollowUpReportsTheRetainedSessionExit(t *testing.T) {
	f := newCopilotFixture(t)
	const followUp = "Continue after the process exit."
	var activities []string
	f.service.backends.Register(worker.Runtime(RuntimeCopilot), observedCopilotBackend{
		Backend: f.service.copilotBackend(),
		dispatched: func(_ worker.Session, req *worker.Request) {
			if strings.HasSuffix(req.Task, followUp) {
				observe := req.ObserveTool
				req.ObserveTool = func(update runtime.ToolUpdate) {
					activities = append(activities, update.Activity)
					observe(update)
				}
			}
		},
	})
	first := f.start(t, "gpt-6.2-sol", "Read the code.")
	if result := f.wait(t, first.RequestID); result.Status != completed {
		t.Fatalf("first request = %s: %s", result.Status, result.Error)
	}
	f.endIdleProcess(t, first.WorkerID)
	next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: followUp}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if result := f.wait(t, next.RequestID); result.Status != completed {
		t.Fatalf("follow-up = %s: %s", result.Status, result.Error)
	}
	if starts := f.starts(t); starts != 2 || !strings.Contains(strings.Join(activities, "\n"), "earlier Copilot CLI process ended") {
		t.Errorf("the follow-up saw %d process starts and activities %q", starts, activities)
	}
}
