//go:build darwin

package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// detached is a command that leaves its group, its session and its parent and
// then writes into beat for good. Its PID is in beat.pid.
func detached(beat string) string {
	return `/usr/bin/perl -MPOSIX -e 'exit if fork; setsid; exit if fork; open P, ">` + beat + `.pid"; print P $$; close P; ` +
		`for (1..3000) { open F, ">>` + beat + `"; print F "x"; close F; select undef, undef, undef, .02 }'`
}

// beats reports whether a detached command still writes.
func beats(t *testing.T, beat string) bool {
	t.Helper()
	size := func() int64 {
		info, err := os.Stat(beat)
		if err != nil {
			return 0
		}
		return info.Size()
	}
	before := size()
	time.Sleep(200 * time.Millisecond)
	return size() != before
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			return
		}
	}
	t.Fatalf("%s did not appear", path)
}

// endLater ends a detached command a failed test leaves behind.
func endLater(t *testing.T, beat string) {
	t.Cleanup(func() {
		data, _ := os.ReadFile(beat + ".pid")
		if pid, err := strconv.Atoi(string(data)); err == nil && pid > 1 && beats(t, beat) {
			process, _ := os.FindProcess(pid)
			_ = process.Kill()
		}
	})
}

// cancelSteps runs steps and cancels the request once the file started holds
// something.
func (w *writerFixture) cancelSteps(t *testing.T, session *Session, started string, steps ...copilottest.Step) (*observed, error) {
	t.Helper()
	seen := &observed{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := Backend{}.Run(session, seen.request(w.fixture, w.descriptor(), copilottest.Steps(steps...), ctx))
		done <- err
	}()
	waitForFile(t, started)
	cancel()
	select {
	case err := <-done:
		return seen, err
	case <-time.After(20 * time.Second):
		t.Fatal("the canceled request did not end")
		return nil, nil
	}
}

func TestCanceledWriterLosesItsCommandsKeepsCopilotAndGoesOnInTheSession(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	beat := w.checkout + "/beat"
	endLater(t, beat)
	if _, err := w.cancelSteps(t, session, beat,
		copilottest.Step{Edit: w.checkout + "/one.txt", Content: "one\n"},
		copilottest.Step{Run: detached(beat) + "; sleep 60", Sandboxed: true},
	); err != nil {
		t.Fatal(err)
	}
	if !beats(t, beat) {
		t.Fatal("the command did not leave its group, so the test shows nothing")
	}
	if err := session.EndWorkerProcesses(); err != nil {
		t.Fatal(err)
	}
	if beats(t, beat) {
		t.Error("a command that left its group outlives the request")
	}
	if !session.Reusable() || session.RestoresAfterStop() {
		t.Error("the cancel ended Copilot")
	}

	if _, _, err := w.run(t, session, copilottest.Step{Git: "git add one.txt"}, copilottest.Step{Git: "git commit -m 'Add one'"}); err != nil {
		t.Fatal(err)
	}
	if prompts := w.prompts(); len(w.starts()) != 1 || strings.Contains(prompts[len(prompts)-1], "New request:") {
		t.Errorf("%d processes, last prompt %q; want the same session", len(w.starts()), prompts[len(prompts)-1])
	}
	if got := w.commits(t); !slices.Equal(got, []string{"Add one", "start"}) {
		t.Errorf("commits = %q", got)
	}
}

// Every command outlives a Copilot that is killed.
func TestCommandsEndWithACopilotThatWasKilled(t *testing.T) {
	shortCancelLimit(t)
	w := newWriter(t, copilottest.IgnoreCancel)
	session := w.open(t, w.descriptor())
	beat, temporary := w.checkout+"/beat", session.conn.temporary
	endLater(t, beat)
	if _, err := w.cancelSteps(t, session, beat, copilottest.Step{Run: detached(beat) + "; sleep 60", Sandboxed: true}); err != nil {
		t.Fatal(err)
	}
	if session.Reusable() || session.RestoresAfterStop() {
		t.Error("a session that did not answer the cancel goes on")
	}
	if beats(t, beat) {
		t.Error("a command outlives its Copilot")
	}
	if err := session.EndWorkerProcesses(); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(temporary); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the temporary directory stayed: %v", err)
	}
}

// Copilot starts a turn of its own once a background command ends that
// outlived the cancel. It must not work outside of a request.
func TestCanceledBackgroundCommandEndsCopilotAndTheNextRequestLoadsTheSession(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	beat := w.checkout + "/beat"
	endLater(t, beat)
	seen, err := w.cancelSteps(t, session, beat,
		copilottest.Step{Run: detached(beat) + "; sleep 60", Sandboxed: true, Background: true},
		copilottest.Step{Run: "sleep 60"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if session.Reusable() || !session.RestoresAfterStop() {
		t.Error("Copilot goes on although a background command outlived the cancel")
	}
	if err := session.EndWorkerProcesses(); err != nil {
		t.Error(err)
	}
	if beats(t, beat) {
		t.Error("the background command still runs")
	}
	for _, line := range w.rawEntries() {
		if strings.Contains(string(line), "own_turn") {
			t.Error("Copilot worked outside of a request")
		}
	}

	d := w.descriptor()
	d.ResumeSessionID = session.ID()
	next, reply, err := Backend{}.Run(nil, seen.request(w.fixture, d, "Continue.", t.Context()))
	if err != nil || !strings.HasSuffix(reply, "Answer: Continue.") {
		t.Fatalf("next request = %q, %v", reply, err)
	}
	defer next.Close()
	if next.(*Session).ID() != session.ID() || !next.(*Session).resumed {
		t.Error("the next request runs in another session")
	}
}

func failToEndCommands(t *testing.T) (restore func()) {
	t.Helper()
	previous := endCommands
	endCommands = func(*sandbox.ProcessMarker) error { return errors.New("2 processes still run") }
	restore = func() { endCommands = previous }
	t.Cleanup(restore)
	return restore
}

// What the commands are found by stays until they are known to have ended.
func TestCommandsThatCouldNotBeEndedAreLookedForAgain(t *testing.T) {
	t.Run("by the session", func(t *testing.T) { testCommandsLookedForAgain(t, false) })
	t.Run("by the removal of the home", func(t *testing.T) { testCommandsLookedForAgain(t, true) })
}

func testCommandsLookedForAgain(t *testing.T, byHome bool) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	temporary := session.conn.temporary
	restore := failToEndCommands(t)
	if _, _, err := w.run(t, session, copilottest.Step{Run: "true"}); err != nil {
		t.Fatal(err)
	}
	if err := session.EndWorkerProcesses(); err == nil || !strings.Contains(err.Error(), "still run") {
		t.Errorf("end = %v, want the failure", err)
	}
	session.Close()
	if err := session.EndWorkerProcesses(); err == nil {
		t.Error("the end of Copilot hides the failure")
	}
	if _, err := os.Lstat(temporary); err != nil {
		t.Errorf("the directory the commands are found by is gone: %v", err)
	}
	if left := (Backend{}).DeleteStoredSessions(t.Context(), w.descriptor(), "", []string{"id"}); len(left) != 1 {
		t.Error("the home was removed while a command may still run")
	}

	restore()
	// The service can try again without the session, which then knows it too.
	if byHome {
		if left := (Backend{}).DeleteStoredSessions(t.Context(), w.descriptor(), "", []string{"id"}); len(left) != 0 {
			t.Errorf("the home stayed: %v", left)
		}
	}
	if err := session.EndWorkerProcesses(); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(temporary); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the temporary directory stayed: %v", err)
	}
	if record, err := recordedProcess(w.home); err != nil || record.group != 0 {
		t.Errorf("record = %+v, %v; want none", record, err)
	}
}

func TestGitCommandThatDoesNotEndFailsTheRequestAndHoldsTheWorktree(t *testing.T) {
	shorten(t, &defaultGitToolLimits.canceled, 100*time.Millisecond)
	shorten(t, &defaultGitToolLimits.stop, 100*time.Millisecond)
	for _, name := range []string{"still runs afterwards", "ends while Copilot is ended"} {
		t.Run(name, func(t *testing.T) {
			started, release := filepath.Join(t.TempDir(), "started"), make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			defer finish()
			if name == "ends while Copilot is ended" {
				previous := afterProcessWait
				afterProcessWait = finish
				t.Cleanup(func() { afterProcessWait = previous })
			}
			w := newWriter(t)
			session := w.open(t, w.descriptor())
			session.gitTool.run = func(context.Context, context.Context, string) gitOutcome {
				w.write(t, started, "x")
				<-release
				return gitOutcome{}
			}
			_, err := w.cancelSteps(t, session, started, copilottest.Step{Git: "git add ."})
			if err == nil || !strings.Contains(err.Error(), "did not end in time") || session.Reusable() {
				t.Errorf("request = %v, reusable %v; want the failure and no process", err, session.Reusable())
			}
			if name == "still runs afterwards" {
				if err := session.EndWorkerProcesses(); err == nil || !strings.Contains(err.Error(), "still runs") {
					t.Errorf("end = %v, want the running Git command", err)
				}
				finish()
			}
			for deadline := time.Now().Add(5 * time.Second); session.EndWorkerProcesses() != nil; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the ended Git command still holds the worktree")
				}
			}
		})
	}
}

// A cancel that comes while a commit runs, before or after it moved the
// branch, leaves that commit, no lock and the index of the branch. Nothing
// further of the line starts, and no other call.
func TestCancelDuringACommitLetsItFinish(t *testing.T) {
	for _, moment := range []string{"before it moved the branch", "after it moved the branch"} {
		t.Run(moment, func(t *testing.T) {
			w := newWriter(t)
			session := w.open(t, w.descriptor())
			w.write(t, w.checkout+"/one.txt", "one\n")
			w.git(t, "add", "one.txt")
			started := filepath.Join(t.TempDir(), "started")
			session.gitTool.run = func(ctx, next context.Context, command string) gitOutcome {
				cancel := func() { w.write(t, started, "x"); <-next.Done() }
				if moment == "before it moved the branch" {
					cancel()
				}
				// The step runs already when the cancel comes.
				outcome := session.runGit(ctx, ctx, command)
				if moment == "after it moved the branch" {
					if got := w.commits(t)[0]; got != "Add one" {
						t.Errorf("the branch is at %q before the cancel", got)
					}
					cancel()
				}
				return outcome
			}
			seen, err := w.cancelSteps(t, session, started,
				copilottest.Step{Git: "git commit -m 'Add one'"}, copilottest.Step{Git: "git commit --allow-empty -m 'Second'"})
			if err != nil {
				t.Fatal(err)
			}
			if err := session.EndWorkerProcesses(); err != nil || !session.Reusable() {
				t.Errorf("end = %v, reusable %v", err, session.Reusable())
			}
			if got := w.commits(t); !slices.Equal(got, []string{"Add one", "start"}) {
				t.Errorf("commits = %q, want the one that ran", got)
			}
			if status := w.git(t, "status", "--porcelain"); status != "" {
				t.Errorf("status = %q", status)
			}
			if locks, _ := filepath.Glob(w.repository + "/.git/worktrees/worker-1/*.lock"); len(locks) != 0 {
				t.Errorf("locks stayed: %q", locks)
			}
			if step := seen.final()["step-1"]; step.ExitCode == nil || *step.ExitCode != 0 {
				t.Errorf("the commit's step = %+v, want its result", step)
			}
		})
	}
}

// The cancel reaches the broker: a line whose request was canceled starts
// nothing more.
func TestCanceledRequestStartsNoFurtherGitStep(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	w.write(t, w.checkout+"/one.txt", "one\n")
	started := filepath.Join(t.TempDir(), "started")
	session.gitTool.run = func(ctx, next context.Context, command string) gitOutcome {
		w.write(t, started, "x")
		<-next.Done()
		return session.runGit(ctx, next, command)
	}
	seen, err := w.cancelSteps(t, session, started, copilottest.Step{Git: "git add one.txt && git commit -m 'Add one'"})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.commits(t); !slices.Equal(got, []string{"start"}) {
		t.Errorf("commits = %q, want none after the cancel", got)
	}
	if step := seen.final()["step-1"]; step.ExitCode == nil || *step.ExitCode == 0 || !strings.Contains(*step.Output, "0 of the 2 commands") {
		t.Errorf("step = %+v, want how far the line got", step)
	}
}

// After the death of the service the guard ends Copilot, and the commands go
// on. The next start ends them, and opens their directory only afterwards.
func TestCommandsOfADeadServiceEndBeforeTheNextStart(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("directory gone %v", gone), func(t *testing.T) {
			w := newWriter(t)
			temporary, err := newTemporaryDirectory()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(temporary.remove)
			start := func(writable ...string) string {
				beat := canonical(t, t.TempDir()) + "/beat"
				endLater(t, beat)
				rules := `(subpath "` + filepath.Dir(beat) + `")`
				for _, path := range writable {
					rules += ` (subpath "` + path + `")`
				}
				// No pipe: the command keeps it open.
				if err := exec.Command("/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)(deny file-write*)(allow file-write* "+rules+")",
					"/bin/sh", "-c", detached(beat)).Run(); err != nil {
					t.Fatal(err)
				}
				waitForFile(t, beat)
				return beat
			}
			own, other, broad := start(temporary.dir.Path()), start(), start(temporary.root)

			ended := groupOf(t, "exec sleep 60")
			if err := errors.Join(os.MkdirAll(w.home, 0o700), recordProcess(w.home, ended.Process.Pid, temporary.root)); err != nil {
				t.Fatal(err)
			}
			if err := processgroup.Kill(ended.Process.Pid); err != nil {
				t.Fatal(err)
			}
			_ = ended.Wait()
			if gone {
				temporary.remove()
			} else if err := temporary.close(); err != nil {
				t.Fatal(err)
			}
			previous := endCommands
			t.Cleanup(func() { endCommands = previous })
			endCommands = func(marker *sandbox.ProcessMarker) error {
				if info, err := os.Lstat(temporary.root); err != nil || !gone && info.Mode().Perm() != 0o500 {
					t.Errorf("the directory while the commands run = %v, %v; want it closed", info, err)
				}
				return previous(marker)
			}

			if err := (Backend{}).EndLeftoverProcesses(t.Context(), w.descriptor()); err != nil {
				t.Fatal(err)
			}
			if beats(t, own) {
				t.Error("a command of the dead service still runs")
			}
			if !beats(t, other) || !beats(t, broad) {
				t.Error("a command of another sandbox was ended")
			}
			if _, err := os.Lstat(temporary.root); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the directory stayed: %v", err)
			}
			if record, err := recordedProcess(w.home); err != nil || record.group != 0 {
				t.Errorf("record = %+v, %v; want none", record, err)
			}
		})
	}
}

// Anyone can write where the temporary directories lie.
func TestSearchForLeftCommandsFollowsNoLink(t *testing.T) {
	outside := t.TempDir()
	temporary, err := newTemporaryDirectory()
	if err != nil {
		t.Fatal(err)
	}
	temporary.remove()
	if err := os.Symlink(outside, temporary.root); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(temporary.root)
	if err := endLeftCommands(temporary.root); err == nil {
		t.Error("a link counts as the temporary directory")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("the search wrote %v through the link", entries)
	}
}

// A Copilot that exited between two requests is replaced: the writer gets a
// new process with a Git tool of its own and goes on in its worktree.
func TestWriterWhoseProcessEndedBetweenRequestsGoesOnInANewOne(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	if _, _, err := w.run(t, session, copilottest.Step{Edit: w.checkout + "/one.txt", Content: "one\n"}); err != nil {
		t.Fatal(err)
	}
	if err := processgroup.Kill(session.conn.process.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if session.WaitForWork(nil) {
		t.Fatal("the session goes on without its process")
	}

	seen := &observed{}
	request := seen.request(w.fixture, w.descriptor(), copilottest.Steps(
		copilottest.Step{Git: "git add one.txt"}, copilottest.Step{Git: "git commit -m 'Add one'"}), t.Context())
	request.History = "Earlier request: Add a file."
	next, _, err := Backend{}.Run(session, request)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if got := w.commits(t); !slices.Equal(got, []string{"Add one", "start"}) {
		t.Errorf("commits = %q", got)
	}
	if prompts := w.prompts(); !strings.Contains(prompts[len(prompts)-1], "Earlier request: Add a file.") || !strings.Contains(prompts[len(prompts)-1], gitToolName) {
		t.Errorf("the new session got neither charter nor excerpts: %q", prompts[len(prompts)-1])
	}
	if status, _ := callGitTool(t, session.gitTool, session.gitTool.token, nil, "git add .", "old"); status != 0 {
		t.Errorf("the Git tool of the ended process still answers: %d", status)
	}
	if status, _ := callGitTool(t, next.(*Session).gitTool, session.gitTool.token, nil, "git add .", "old"); status != 401 {
		t.Errorf("the new Git tool takes the old token with status %d, want 401", status)
	}
	if !slices.ContainsFunc(seen.tools, func(update runtime.ToolUpdate) bool { return strings.Contains(update.Activity, "process ended") }) {
		t.Errorf("the request does not say that the process ended: %+v", seen.tools)
	}
}

// Nothing that no request asked for goes on between two requests.
func TestModelCallBetweenRequestsEndsCopilotAndTheNextRequestLoadsTheSession(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	params, _ := json.Marshal(object{"sessionId": session.(*Session).sessionID, "type": "model.call_start", "data": object{"model": "auto"}})
	session.(*Session).conn.messages <- message{Method: sessionEventMethod, Params: params}
	if session.WaitForWork(nil) || session.Reusable() {
		t.Fatal("Copilot goes on without a request")
	}
	var seen observed
	next, reply, err := Backend{}.Run(session, seen.request(f, d, "Continue.", t.Context()))
	if err != nil || !strings.HasSuffix(reply, "Answer: Continue.") {
		t.Fatalf("next request = %q, %v", reply, err)
	}
	defer next.Close()
	if loads := f.loads(); len(loads) != 1 || next.(*Session).ID() != session.(*Session).ID() {
		t.Errorf("%d sessions loaded, want the worker's", len(loads))
	}
}

// A writer takes a message mid-turn, and the request ends with one reply.
func TestWriterTakesAMessageSentNow(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	var seen observed
	steering := &worker.Steering{}
	run := seen.startRunning(t, w.fixture, session, w.descriptor(), copilottest.WaitTask, steering)
	if err := send(t, steering, "Also check the docs. "+copilottest.FinishMessage, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	run.wait(t, 5*time.Second)
	if run.err != nil || !strings.Contains(run.reply, "Also: Also check the docs.") || !session.Reusable() {
		t.Errorf("request = %q, %v, reusable %v", run.reply, run.err, session.Reusable())
	}
}

// Copilot can start its own turn while the request still winds down.
func TestOwnTurnRightAfterACancelEndsCopilot(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	started := w.checkout + "/started"
	var usage []worker.Credits
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	seen := &observed{}
	request := seen.request(w.fixture, w.descriptor(), copilottest.Steps(
		copilottest.Step{Run: "echo x > started; sleep 0.6", Background: true}, copilottest.Step{Run: "sleep 60"}), ctx)
	request.RecordCopilotCredits = func(_ string, _ worker.SessionCredits, reading worker.RequestUsage) error {
		if reading.Credits != nil {
			usage = append(usage, *reading.Credits)
		}
		return nil
	}
	done := make(chan error, 1)
	go func() { _, _, err := Backend{}.Run(session, request); done <- err }()
	waitForFile(t, started)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	session.Close()
	if !session.RestoresAfterStop() {
		t.Error("Copilot went on with a turn nobody asked for")
	}
	if len(usage) == 0 || usage[len(usage)-1].State != worker.CreditsPartial {
		t.Errorf("credits = %+v, want those of the turn with the canceled request, as partial", usage)
	}
	if !slices.ContainsFunc(w.rawEntries(), func(line []byte) bool { return strings.Contains(string(line), "own_turn") }) {
		t.Fatal("the fake started no turn of its own, so the test shows nothing")
	}
}

// capReached is Copilot's message that the session reached its credit cap.
func capReached(session *Session) message {
	params, _ := json.Marshal(object{"sessionId": session.sessionID, "type": "session.error",
		"data": object{"errorType": "session_limits", "errorCode": "ai_credit_soft_cap_exhausted", "message": "Session limit reached."}})
	return message{Method: sessionEventMethod, Params: params}
}

// What Copilot sent before its process was ended still counts.
func TestEndedProcessLosesNoCreditCap(t *testing.T) {
	t.Run("blocked prompt", func(t *testing.T) {
		f := newFixture(t, copilottest.StopReading)
		opened, d := f.openWorker(t)
		session := opened.(*Session)
		var seen observed
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		request := seen.request(f, d, strings.Repeat("a", 1<<20), ctx)
		// Called once the messages from before the request are read.
		request.ObserveUsage = func(worker.UsageUpdate) { session.conn.messages <- capReached(session) }
		time.AfterFunc(50*time.Millisecond, cancel)
		if _, _, err := (Backend{}).Run(session, request); err != nil {
			t.Fatal(err)
		}
		if session.creditMeter.state.Exhausted == "" {
			t.Error("the cap was lost with the process")
		}
	})
	t.Run("Git command that does not end", func(t *testing.T) {
		shorten(t, &defaultGitToolLimits.canceled, 300*time.Millisecond)
		shorten(t, &defaultGitToolLimits.stop, 300*time.Millisecond)
		w := newWriter(t, copilottest.CreditErrorAfterCancel)
		session := w.open(t, w.descriptor())
		started, release := filepath.Join(t.TempDir(), "started"), make(chan struct{})
		defer close(release)
		session.gitTool.run = func(context.Context, context.Context, string) gitOutcome {
			w.write(t, started, "x")
			<-release
			return gitOutcome{}
		}
		if _, err := w.cancelSteps(t, session, started, copilottest.Step{Git: "git add ."}); err == nil {
			t.Error("the request did not fail")
		}
		if session.creditMeter.state.Exhausted == "" {
			t.Error("the cap was lost with the process")
		}
	})
}

// A permission Copilot asks for outside of a request is never given.
func TestPermissionOutsideOfARequestIsRefused(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	request := commandRequest("touch late.txt")
	params, _ := json.Marshal(object{"sessionId": session.sessionID, "toolCall": request, "options": []object{{"optionId": "allow_once", "kind": "allow_once"}}})
	session.conn.messages <- message{ID: json.RawMessage("77"), Method: "session/request_permission", Params: params}
	if _, _, err := w.run(t, session, copilottest.Step{Run: "true"}); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(w.entries(), func(entry logEntry) bool { return strings.Contains(string(entry.Error), "-32601") }) {
		t.Error("the late permission request was not refused")
	}
}

// The start of the service and a request can clean up after the same process
// at once.
func TestCleanupsOfOneHomeDoNotGetInEachOthersWay(t *testing.T) {
	home := t.TempDir()
	temporary, err := newTemporaryDirectory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(temporary.remove)
	ended := groupOf(t, "exec sleep 60")
	if err := errors.Join(recordProcess(home, ended.Process.Pid, temporary.root), temporary.close(), processgroup.Kill(ended.Process.Pid)); err != nil {
		t.Fatal(err)
	}
	_ = ended.Wait()
	var looks atomic.Int32
	previous := endCommands
	t.Cleanup(func() { endCommands = previous })
	endCommands = func(marker *sandbox.ProcessMarker) error {
		looks.Add(1)
		time.Sleep(100 * time.Millisecond)
		return previous(marker)
	}

	results := make(chan error, 3)
	for range cap(results) {
		go func() { results <- endPreviousProcess(t.Context(), home) }()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if looks.Load() != 1 {
		t.Errorf("%d cleanups looked for the commands, want the first one only", looks.Load())
	}
}
