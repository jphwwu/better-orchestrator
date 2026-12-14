package copilot

import (
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// holdExit pauses the reader after Wait closed stdin and before it releases
// the guard or removes the process record.
func holdExit(t *testing.T) (arm func(), reaped <-chan struct{}, release func()) {
	t.Helper()
	armed, reached, resume := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { afterProcessWait = func() {} })
	afterProcessWait = func() {
		select {
		case <-armed:
			once.Do(func() { close(reached) })
			<-resume
		default:
		}
	}
	return func() { close(armed) }, reached, sync.OnceFunc(func() { close(resume) })
}

func endBeforeCleanup(t *testing.T, conn *connection, reaped <-chan struct{}) {
	t.Helper()
	if err := conn.process.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reaped:
	case <-time.After(5 * time.Second):
		t.Fatal("the Copilot process was not reaped")
	}
}

func TestRequestReplacesCopilotWhileExitCleanupIsPending(t *testing.T) {
	for _, name := range []string{"before checking reuse", "after checking reuse"} {
		t.Run(name, func(t *testing.T) {
			arm, reaped, release := holdExit(t)
			defer release()
			f := newFixture(t)
			session, d := f.openWorker(t)
			var earlier observed
			if _, _, err := (Backend{}).Run(session, earlier.request(f, d, "Earlier task", t.Context())); err != nil {
				t.Fatal(err)
			}
			conn := session.(*Session).conn
			arm()

			var next observed
			req := next.request(f, d, "Next task.", t.Context())
			req.History = "Earlier request: Earlier task\nReply: Earlier answer."
			checked, proceed := make(chan struct{}), make(chan struct{})
			resumeRequest := sync.OnceFunc(func() { close(proceed) })
			defer resumeRequest()
			if name == "after checking reuse" {
				pause := sync.OnceFunc(func() {
					close(checked)
					<-proceed
				})
				req.ObserveUsage = func(worker.UsageUpdate) { pause() }
			} else {
				endBeforeCleanup(t, conn, reaped)
			}
			run := &running{done: make(chan struct{})}
			go func() {
				defer close(run.done)
				run.session, run.reply, run.err = Backend{}.Run(session, req)
			}()
			if name == "after checking reuse" {
				select {
				case <-checked:
				case <-time.After(5 * time.Second):
					t.Fatal("request did not check reuse")
				}
				endBeforeCleanup(t, conn, reaped)
				resumeRequest()
			}
			waitForCloseToStart(t, conn)
			release()
			run.wait(t, 5*time.Second)
			if run.session != nil {
				defer run.session.Close()
			}
			if run.err != nil {
				t.Fatal(run.err)
			}
			if len(f.starts()) != 2 {
				t.Fatalf("%d processes, want a replacement", len(f.starts()))
			}
			if !slices.ContainsFunc(next.tools, func(update runtime.ToolUpdate) bool {
				return strings.Contains(update.Activity, "process ended")
			}) {
				t.Fatalf("no process replacement note: %+v", next.tools)
			}
			if prompts := f.prompts(); len(prompts) != 2 || !strings.Contains(prompts[1], "Earlier answer.") ||
				!strings.HasSuffix(prompts[1], "Next task.") {
				t.Fatalf("prompts = %q, want the earlier prompt and one follow-up with excerpts", prompts)
			}
		})
	}
}

// A request either starts closing the connection, or fails a write and
// marks it killed. In both paths the cleanup can then proceed.
func waitForCloseToStart(t *testing.T, conn *connection) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !conn.killed.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the connection did not start closing")
		}
		goruntime.Gosched()
	}
}

func TestClosingCopilotWaitsForExitCleanup(t *testing.T) {
	arm, reaped, release := holdExit(t)
	defer release()
	f := newFixture(t)
	child := filepath.Join(t.TempDir(), "child")
	copilottest.Set(t, copilottest.ChildVariable, child)
	session, _ := f.openWorker(t)
	if _, err := os.Stat(child); err != nil {
		t.Fatalf("the fake did not start a child: %v", err)
	}
	conn := session.(*Session).conn
	arm()
	endBeforeCleanup(t, conn, reaped)
	reusable := session.Reusable()
	done := make(chan struct{})
	go func() {
		session.Close()
		close(done)
	}()
	waitForCloseToStart(t, conn)
	select {
	case <-done:
		t.Fatal("Close returned before exit cleanup")
	default:
	}
	release()
	<-done
	if reusable {
		t.Error("session was reusable while exit cleanup was pending")
	}
	if !processgroup.Gone(conn.process.Process.Pid) {
		t.Error("the process group survived Close")
	}
	select {
	case <-conn.guardExited:
	default:
		t.Error("the guard survived Close")
	}
	if _, err := conn.lease.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("guard lease after Close: %v, want closed", err)
	}
	if _, err := os.Stat(filepath.Join(f.home, processFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("process record after Close: %v, want removed", err)
	}
}

// Without its output the process can serve no request. It must not stay
// behind when nobody closes the session, as for an idle worker.
func TestCopilotThatOnlyClosedItsOutputIsEnded(t *testing.T) {
	previous := exitGrace
	exitGrace = 50 * time.Millisecond
	t.Cleanup(func() { exitGrace = previous })
	f := newFixture(t, copilottest.CloseOutputAfterCancel)
	session, d := f.openWorker(t)
	var seen observed
	run := seen.startRunning(t, f, session, d, copilottest.WaitTask, nil)
	run.cancel()
	run.wait(t, 3*time.Second)

	conn := session.(*Session).conn
	select {
	case <-conn.exited:
	case <-time.After(5 * time.Second):
		session.Close()
		t.Fatal("the process still runs after it closed its output")
	}
	if session.Reusable() || !processgroup.Gone(conn.process.Process.Pid) {
		t.Error("the process group survived")
	}
}
