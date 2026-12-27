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
	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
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

func TestStoppedWriterLosesItsCommandsAndGoesOnInItsSession(t *testing.T) {
	for _, name := range []string{"canceled", "failed"} {
		t.Run(name, func(t *testing.T) {
			scenario := ""
			if name == "failed" {
				scenario = copilottest.RefusalEndsTurn
			}
			w := newWriter(t, scenario)
			session := w.open(t, w.descriptor())
			beat, temporary := w.checkout+"/beat", session.conn.temporary
			endLater(t, beat)
			steps := []copilottest.Step{
				{Edit: w.checkout + "/one.txt", Content: "one\n"},
				{Run: detached(beat) + "; sleep 0.2", Sandboxed: true},
			}
			if name == "failed" {
				if _, _, err := w.run(t, session, append(steps, copilottest.Step{Run: "git tag v1"})...); err == nil {
					t.Fatal("the request did not fail")
				}
			} else if _, err := w.cancelSteps(t, session, beat, append(steps, copilottest.Step{Run: "sleep 60"})...); err != nil {
				t.Fatal(err)
			}
			if err := session.EndWorkerProcesses(); err != nil {
				t.Error(err)
			}
			if beats(t, beat) {
				t.Error("a command that left its group outlives the request")
			}
			if _, err := os.Lstat(temporary); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the temporary directory stayed: %v", err)
			}

			next, _, err := Backend{}.Run(session, (&observed{}).request(w.fixture, w.descriptor(), copilottest.Steps(
				copilottest.Step{Git: "git add one.txt"}, copilottest.Step{Git: "git commit -m 'Add one'"}), t.Context()))
			if err != nil {
				t.Fatal(err)
			}
			defer next.Close()
			if prompts := w.prompts(); len(w.starts()) != 2 || len(w.loads()) != 1 || strings.Contains(prompts[len(prompts)-1], "New request:") {
				t.Errorf("%d processes and %d loads, last prompt %q; want the session in a second process", len(w.starts()), len(w.loads()), prompts[len(prompts)-1])
			}
			if got := w.commits(t); !slices.Equal(got, []string{"Add one", "start"}) {
				t.Errorf("commits = %q", got)
			}
		})
	}
}

// A completed request keeps Copilot, without the commands it left.
func TestCompletedWriterKeepsCopilotWithoutItsCommands(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	beat := w.checkout + "/beat"
	endLater(t, beat)
	if _, _, err := w.run(t, session, copilottest.Step{Run: detached(beat) + "; sleep 0.2", Sandboxed: true}); err != nil {
		t.Fatal(err)
	}
	if !beats(t, beat) {
		t.Fatal("the command ended with the request, so the test shows nothing")
	}
	if err := session.EndWorkerProcesses(); err != nil || !session.Reusable() {
		t.Errorf("end = %v, reusable %v", err, session.Reusable())
	}
	if beats(t, beat) {
		t.Error("a command that left its group outlives the request")
	}
}

// The Git tool takes calls from the moment the prompt goes out, so nothing of a
// turn without a request reaches the broker.
func TestGitToolRunsNothingBeforeThePromptGoesOut(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	var runs atomic.Int32
	session.gitTool.run = func(context.Context, context.Context, string) gitOutcome {
		runs.Add(1)
		return gitOutcome{report: "ran"}
	}
	request := (&observed{}).request(w.fixture, w.descriptor(), copilottest.Steps(copilottest.Step{Git: "git add ."}), t.Context())
	// Called after the messages from before the request are read.
	early := sync.OnceFunc(func() {
		if _, body := callGitTool(t, session.gitTool, session.gitTool.Token, nil, "git add .", "early"); !strings.Contains(body, gitCallBetween) {
			t.Errorf("a call before the prompt = %s", body)
		}
	})
	request.ObserveUsage = func(worker.UsageUpdate) { early() }
	if _, _, err := (Backend{}).Run(session, request); err != nil {
		t.Fatal(err)
	}
	if runs.Load() != 1 {
		t.Errorf("the broker ran %d times, want only the call of the request", runs.Load())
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

// The background command can also end while Copilot still has time to save the
// session. The turn it starts then ends at once.
func TestOwnTurnInTheTimeToSaveEndsCopilot(t *testing.T) {
	w := newWriter(t, copilottest.OwnTurnGoesOn)
	session := w.open(t, w.descriptor())
	started := w.checkout + "/started"
	if _, err := w.cancelSteps(t, session, started,
		copilottest.Step{Run: "until grep -q '\"stop_reason\":\"cancelled\"' " + w.log + "; do sleep 0.02; done", Background: true},
		copilottest.Step{Run: "echo x > started; sleep 60"},
	); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(w.log)
	if err != nil || !strings.Contains(string(log), "own_turn") {
		t.Fatalf("Copilot started no turn of its own, so the test shows nothing: %v", err)
	}
	if strings.Contains(string(log), "own_command") {
		t.Error("the turn went on")
	}
	if session.Reusable() || !session.RestoresAfterStop() {
		t.Error("the process goes on, or its session is given up")
	}
}

func failToEndCommands(t *testing.T) (restore func()) {
	t.Helper()
	previous := endCommands
	endCommands = func(*sandbox.ProcessMarker) error { return errors.New("2 processes still run") }
	orderBeforeTheEnd(t)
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
	d := w.descriptor()
	d.OwnerDirectory = runtimeowner.Directory(w.state(), filepath.Base(w.home))
	session := w.open(t, d)
	previous := settleTemporary
	t.Cleanup(func() { settleTemporary = previous })
	settleTemporary = func(context.Context, string, string, string) error { return errors.New("2 processes still run") }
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
	if left := (Backend{}).DeleteStoredSessions(t.Context(), d, "", []string{"id"}); len(left) != 1 {
		t.Error("the home was removed while a command may still run")
	}

	restore()
	settleTemporary = previous
	// The service can try again without the session, which then knows it too.
	if byHome {
		if left := (Backend{}).DeleteStoredSessions(t.Context(), d, "", []string{"id"}); len(left) != 0 {
			t.Errorf("the home stayed: %v", left)
		}
	}
	if err := session.EndWorkerProcesses(); err != nil {
		t.Error(err)
	}
	if err := runtimeowner.Collect(t.Context(), d.OwnerDirectory, func() bool { return true }); err != nil {
		t.Fatal(err)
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
	started, release := filepath.Join(t.TempDir(), "started"), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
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
	if err := session.EndWorkerProcesses(); err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Errorf("end = %v, want the running Git command", err)
	}
	finish()
	for deadline := time.Now().Add(5 * time.Second); session.EndWorkerProcesses() != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the ended Git command still holds the worktree")
		}
	}
}

// The cancel comes while Git works on a step: that step finishes, and the next
// one of the same line does not start, nor does another call. A thousand files
// keep Git busy, though not for the time a canceled step gets, and the broker's
// record shows when it works.
func TestCancelDuringAGitStepLetsItFinish(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	const files = 1000
	if err := os.Mkdir(w.checkout+"/many", 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range files {
		if err := os.WriteFile(fmt.Sprintf("%s/many/%d", w.checkout, i), fmt.Appendf(nil, "%d\n", i), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w.git(t, "add", "--intent-to-add", "many")

	running := w.repository + "/.git/worktrees/worker-1/better-orchestrator-git/process.json"
	seen, err := w.cancelSteps(t, session, running,
		copilottest.Step{Git: "git commit -am 'Add many' && git commit --allow-empty -m 'Second of the line'"},
		copilottest.Step{Git: "git commit --allow-empty -m 'Another call'"})
	if err != nil {
		t.Fatal(err)
	}
	step := seen.final()["step-1"]
	if step.Output == nil || !strings.Contains(*step.Output, "ran 1 of the 2 commands") {
		t.Fatalf("step = %+v, want the line stopped after its first command", step)
	}
	if err := session.EndWorkerProcesses(); err != nil {
		t.Errorf("end = %v", err)
	}
	if got := w.commits(t); !slices.Equal(got, []string{"Add many", "start"}) {
		t.Errorf("commits = %q, want the one that ran", got)
	}
	if committed := strings.Count(w.git(t, "ls-tree", "-r", "--name-only", "HEAD", "many/"), "\n") + 1; committed != files {
		t.Errorf("the commit holds %d files, want %d", committed, files)
	}
	if status := w.git(t, "status", "--porcelain"); status != "" {
		t.Errorf("status = %.200q", status)
	}
	if locks, _ := filepath.Glob(w.repository + "/.git/worktrees/worker-1/*.lock"); len(locks) != 0 {
		t.Errorf("locks stayed: %q", locks)
	}
}

// A step that runs at the cancel can take longer than Copilot gets to save the
// session, and can read its message from the temporary directory only then.
func TestGitStepFindsItsMessageAfterCopilotHasEnded(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	temporary := session.conn.temporary
	messageFile := temporary + "/" + writableDirectory + "/message"
	w.write(t, messageFile, "From a file\n")
	w.write(t, w.checkout+"/a.txt", "changed\n")
	started := filepath.Join(t.TempDir(), "started")
	session.gitTool.run = func(ctx, _ context.Context, command string) gitOutcome {
		w.write(t, started, "x")
		for session.conn.exitStatus.Load() == nil {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		// The step itself started before the cancel.
		return session.runGit(ctx, context.Background(), command)
	}
	if _, err := w.cancelSteps(t, session, started, copilottest.Step{Git: "git commit -a -F " + messageFile}); err != nil {
		t.Fatal(err)
	}
	if got := w.commits(t); !slices.Equal(got, []string{"From a file", "start"}) {
		t.Errorf("commits = %q, want the one that ran", got)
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

			ended, records := startRecordedFixture(t, w.home, temporary)
			if err := processgroup.Kill(ended.Process.Pid); err != nil {
				t.Fatal(err)
			}
			_ = ended.Wait()
			if gone {
				temporary.remove()
			} else if err := temporary.close(); err != nil {
				t.Fatal(err)
			}
			previous := settleTemporary
			t.Cleanup(func() { settleTemporary = previous })
			settleTemporary = func(ctx context.Context, dir, id, path string) error {
				if info, err := os.Lstat(temporary.root); !gone && (err != nil || info.Mode().Perm() != 0o500) {
					t.Errorf("the directory while the commands run = %v, %v; want it closed", info, err)
				}
				err := previous(ctx, dir, id, path)
				if info, statErr := os.Lstat(temporary.root); statErr != nil || !gone && info.Mode().Perm() != 0o500 {
					t.Errorf("the sandbox marker directory after settlement = %v, %v", info, statErr)
				}
				return err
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
			if err := runtimeowner.Collect(t.Context(), records, func() bool { return true }); err != nil {
				t.Fatal(err)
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

// A writer that stays open for more than three days loses the empty protected
// directory to the cleaning of /tmp, while its temporary directory is closed.
// The search for its commands makes it again and closes the directory again.
func TestSearchForCommandsMakesAMissingProtectedDirectoryAgain(t *testing.T) {
	temporary, err := newTemporaryDirectory()
	if err != nil {
		t.Fatal(err)
	}
	defer temporary.remove()
	if err := temporary.close(); err != nil {
		t.Fatal(err)
	}
	commands, err := commandsOf(temporary.root)
	if err != nil {
		t.Fatal(err)
	}
	protected := filepath.Join(temporary.root, protectedDirectory)
	if err := errors.Join(os.Chmod(temporary.root, 0o700), os.Remove(protected), temporary.close()); err != nil {
		t.Fatal(err)
	}

	if err := endCommands(commands); err != nil {
		t.Fatalf("endCommands = %v; want the commands searched after the cleaning of /tmp", err)
	}
	if info, err := os.Lstat(protected); err != nil || !info.IsDir() {
		t.Errorf("protected = %v, %v; want it made again", info, err)
	}
	if info, err := os.Lstat(temporary.root); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the temporary directory = %v, %v; want mode 0500 again", info, err)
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
	if status, _ := callGitTool(t, session.gitTool, session.gitTool.Token, nil, "git add .", "old"); status != 0 {
		t.Errorf("the Git tool of the ended process still answers: %d", status)
	}
	if status, _ := callGitTool(t, next.(*Session).gitTool, session.gitTool.Token, nil, "git add .", "old"); status != 401 {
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
	var first observed
	if _, _, err := (Backend{}).Run(session, first.request(f, d, "Earlier task.", t.Context())); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(object{"sessionId": session.(*Session).sessionID, "type": "model.call_start", "data": object{"model": "auto"}})
	inject(t, session.(*Session), message{Method: sessionEventMethod, Params: params})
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

// inject puts a message behind what Copilot has sent so far. The session must
// still run.
func inject(t *testing.T, session *Session, event message) {
	t.Helper()
	session.conn.messages <- event
	orderBeforeTheEnd(t)
}

// orderBeforeTheEnd tells the race detector that what the test did so far comes
// before the end of Copilot's output. The reader learns of the end from a read,
// and the detector orders a read only after a write.
func orderBeforeTheEnd(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(os.DevNull, []byte("x"), 0); err != nil {
		t.Error(err)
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
	f := newFixture(t, copilottest.StopReading)
	opened, d := f.openWorker(t)
	session := opened.(*Session)
	var seen observed
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := seen.request(f, d, strings.Repeat("a", 1<<20), ctx)
	// Called once the messages from before the request are read.
	request.ObserveUsage = func(worker.UsageUpdate) { inject(t, session, capReached(session)) }
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, _, err := (Backend{}).Run(session, request); err != nil {
		t.Fatal(err)
	}
	if session.creditMeter.state.Exhausted == "" {
		t.Error("the cap was lost with the process")
	}
}

// A permission Copilot asks for outside of a request is never given.
func TestPermissionOutsideOfARequestIsRefused(t *testing.T) {
	w := newWriter(t)
	session := w.open(t, w.descriptor())
	request := commandRequest("touch late.txt")
	params, _ := json.Marshal(object{"sessionId": session.sessionID, "toolCall": request, "options": []object{{"optionId": "allow_once", "kind": "allow_once"}}})
	inject(t, session, message{ID: json.RawMessage("77"), Method: "session/request_permission", Params: params})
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
	home := filepath.Join(Homes(t.TempDir()), "worker-1")
	temporary, err := newTemporaryDirectory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(temporary.remove)
	ended, _ := startRecordedFixture(t, home, temporary)
	if err := errors.Join(temporary.close(), processgroup.Kill(ended.Process.Pid)); err != nil {
		t.Fatal(err)
	}
	_ = ended.Wait()
	var looks atomic.Int32
	previous := settleTemporary
	t.Cleanup(func() { settleTemporary = previous })
	settleTemporary = func(ctx context.Context, dir, id, path string) error {
		looks.Add(1)
		time.Sleep(100 * time.Millisecond)
		return previous(ctx, dir, id, path)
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

func startRecordedFixture(t *testing.T, home string, temporary temporaryDirectory) (*exec.Cmd, string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := runtimeowner.Directory(filepath.Dir(filepath.Dir(home)), filepath.Base(home))
	marker := runtimeowner.Marker{Writable: temporary.dir.Path(), Protected: filepath.Join(temporary.root, protectedDirectory)}
	attempt, err := runtimeowner.BeginWithTemporary(dir, "copilot", &marker, temporary.root)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("/bin/sleep", "60")
	if err := attempt.Start(command); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	if err := recordOwnedProcess(home, command.Process.Pid, temporary.root, attempt.ID()); err != nil {
		t.Fatal(err)
	}
	return command, dir
}

// spend runs a SpendTask as the service does with a request that waited: with
// the credits it knew when the request before it was answered.
func (f *fixture) spend(t *testing.T, session worker.Session, d worker.Descriptor, known map[string]worker.SessionCredits, task string) (worker.Session, *worker.Credits) {
	t.Helper()
	var seen observed
	d.CopilotSessionCredits = known
	request := seen.request(f, d, copilottest.SpendTask+task, t.Context())
	var last *worker.Credits
	request.RecordCopilotCredits = func(_ string, _ worker.SessionCredits, usage worker.RequestUsage) error {
		if usage.Credits != nil {
			last = usage.Credits
		}
		return nil
	}
	next, _, err := Backend{}.Run(session, request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(next.Close)
	return next, last
}

// The session that takes over counts from what the ended one took last, not
// from what the service knew before.
func TestQueuedRequestPaysOnlyForItselfAfterAnOwnTurn(t *testing.T) {
	const credit = int64(worker.NanoAIUPerCredit)
	for name, test := range map[string]struct {
		first string
		want  worker.Credits
	}{
		"measured":   {"10" + copilottest.OwnTurn + " 14", worker.Credits{State: worker.CreditsExact, NanoAIU: ptr(3 * credit), Measured: true}},
		"unmeasured": {"10" + copilottest.OwnTurn, worker.Credits{State: worker.CreditsPartial}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			opened, d := f.openWorker(t)
			session := opened.(*Session)
			_, first := f.spend(t, session, d, nil, test.first)
			if first.NanoAIU == nil || *first.NanoAIU != 10*credit {
				t.Fatalf("first request = %+v, want 10 credits", first)
			}
			known := map[string]worker.SessionCredits{session.sessionID: {State: worker.CreditsExact, LastNanoAIU: ptr(10 * credit)}}
			// The turn of its own arrives before the next request runs.
			for deadline := time.Now().Add(5 * time.Second); len(session.conn.messages) < 2; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("no turn of its own arrived")
				}
			}
			time.Sleep(50 * time.Millisecond)

			next, got := f.spend(t, session, d, known, "17")
			if next.(*Session).ID() != session.ID() || len(f.loads()) != 1 {
				t.Errorf("%d sessions loaded, want the worker's", len(f.loads()))
			}
			if got == nil || got.State != test.want.State || (got.NanoAIU == nil) != (test.want.NanoAIU == nil) || got.NanoAIU != nil && *got.NanoAIU != *test.want.NanoAIU {
				t.Errorf("next request = %+v, want %+v", got, test.want)
			}
		})
	}
}

func ptr[T any](value T) *T { return &value }

// What arrives while an earlier event is handled belongs to the time before
// the next request too.
func TestEventThatArrivesDuringTheDrainDoesNotReachTheNextRequest(t *testing.T) {
	for name, test := range map[string]struct {
		late func(*Session) message
		// refused says that the next request does not run.
		refused bool
	}{
		"model call": {func(session *Session) message {
			params, _ := json.Marshal(object{"sessionId": session.sessionID, "type": "model.call_start", "data": object{"model": "auto"}})
			return message{Method: sessionEventMethod, Params: params}
		}, false},
		"credit cap": {capReached, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			opened, d := f.openWorker(t)
			session := opened.(*Session)
			var seen observed
			request := seen.request(f, d, copilottest.SpendTask+"10", t.Context())
			armed := false
			request.RecordCopilotCredits = func(string, worker.SessionCredits, worker.RequestUsage) error {
				if armed {
					armed = false
					inject(t, session, test.late(session))
				}
				return nil
			}
			if _, _, err := (Backend{}).Run(session, request); err != nil {
				t.Fatal(err)
			}
			armed = true
			params, _ := json.Marshal(object{"sessionId": session.sessionID, "type": "session.usage_checkpoint", "data": object{"totalNanoAiu": 14 * worker.NanoAIUPerCredit}})
			inject(t, session, message{Method: sessionEventMethod, Params: params})

			next, reply, err := Backend{}.Run(session, seen.request(f, d, "Continue.", t.Context()))
			if next != nil {
				defer next.Close()
			}
			if test.refused {
				if err == nil || !strings.Contains(err.Error(), "Session limit reached") || len(f.prompts()) != 1 {
					t.Errorf("next request = %q, %v after %d prompts; want it refused", reply, err, len(f.prompts()))
				}
				return
			}
			if err != nil || !strings.HasSuffix(reply, "Answer: Continue.") || len(f.starts()) != 2 || len(f.loads()) != 1 {
				t.Errorf("next request = %q, %v in %d processes; want it in a new one", reply, err, len(f.starts()))
			}
		})
	}
}

// A writer whose next process cannot start leaves a session behind that holds
// the worktree until everything has ended.
func TestFailedReopenHoldsTheWorktree(t *testing.T) {
	for _, name := range []string{"commands of the ended process", "commands of the process that did not open"} {
		t.Run(name, func(t *testing.T) {
			w := newWriter(t)
			d := w.descriptor()
			d.OwnerDirectory = runtimeowner.Directory(w.state(), filepath.Base(w.home))
			session := w.open(t, d)
			previousSettlement := settleTemporary
			t.Cleanup(func() { settleTemporary = previousSettlement })
			previous := endCommands
			t.Cleanup(func() { endCommands = previous })
			fail := func(*sandbox.ProcessMarker) error { return errors.New("2 processes still run") }
			if name == "commands of the ended process" {
				endCommands = fail
				orderBeforeTheEnd(t)
			}
			if err := processgroup.Kill(session.conn.process.Process.Pid); err != nil {
				t.Fatal(err)
			}
			<-session.conn.exited
			if name != "commands of the ended process" {
				copilottest.Set(t, copilottest.ScenarioVariable, copilottest.ToolNeedsAuth)
				endCommands = fail
			}
			settleTemporary = func(context.Context, string, string, string) error { return errors.New("2 processes still run") }
			var seen observed
			left, _, err := Backend{}.Run(session, seen.request(w.fixture, d, "Continue.", t.Context()))
			if err == nil {
				t.Fatal("the request ran")
			}
			holder, ok := left.(worker.WorktreeHolder)
			if !ok || holder.Reusable() {
				t.Fatalf("the request left %T, want something that holds the worktree", left)
			}
			// The spent session also knows of a Git command that still runs.
			if name == "commands of the ended process" && left != worker.Session(session) {
				t.Errorf("the request left %T, want the spent session", left)
			}
			if err := holder.EndWorkerProcesses(); err == nil || !strings.Contains(err.Error(), "still run") {
				t.Errorf("end = %v, want the failure", err)
			}
			endCommands = previous
			settleTemporary = previousSettlement
			if err := holder.EndWorkerProcesses(); err != nil {
				t.Errorf("end = %v once everything has ended", err)
			}
			if err := runtimeowner.Collect(t.Context(), d.OwnerDirectory, func() bool { return true }); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A session that never got a prompt has no charter yet, so there is nothing to
// restore when Copilot works before its first request.
func TestOwnTurnBeforeTheFirstRequestLosesNoCharter(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	params, _ := json.Marshal(object{"sessionId": session.(*Session).sessionID, "type": "model.call_start", "data": object{"model": "auto"}})
	inject(t, session.(*Session), message{Method: sessionEventMethod, Params: params})
	var seen observed
	next, _, err := Backend{}.Run(session, seen.request(f, d, "Begin.", t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if prompts := f.prompts(); len(prompts) != 1 || !strings.Contains(prompts[0], readOnlyRule) {
		t.Errorf("prompts = %q, want the charter in the first one", prompts)
	}
}

// Once Copilot was launched, only its connection removes the directory its
// commands are found by.
func TestFailedOpenKeepsTheDirectoryUntilItsCommandsHaveEnded(t *testing.T) {
	w := newWriter(t, copilottest.ToolNeedsAuth)
	d := w.descriptor()
	d.OwnerDirectory = runtimeowner.Directory(w.state(), filepath.Base(w.home))
	restore := failToEndCommands(t)
	previous := settleTemporary
	t.Cleanup(func() { settleTemporary = previous })
	settleTemporary = func(context.Context, string, string, string) error {
		return errors.New("the end is unconfirmed")
	}
	if _, _, err := w.fixture.open(d, ""); err == nil {
		t.Fatal("the session opened")
	}
	record, err := recordedProcess(w.home)
	if err != nil || record.temporary == "" {
		t.Fatalf("record = %+v, %v; want the note of the process", record, err)
	}
	if info, err := os.Lstat(record.temporary); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the directory = %v, %v; want it closed", info, err)
	}
	restore()
	settleTemporary = previous
	if err := (Backend{}).EndLeftoverProcesses(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if err := runtimeowner.Collect(t.Context(), d.OwnerDirectory, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(record.temporary); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the directory stayed: %v", err)
	}
}

// A launch that fails leaves no directory behind.
func TestCopilotThatDoesNotLaunchLeavesNoTemporaryDirectory(t *testing.T) {
	temporary, err := newTemporaryDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(t.Context(), launch{binary: t.TempDir() + "/missing", directory: t.TempDir(), home: t.TempDir(), temporary: temporary.root}); err == nil {
		t.Fatal("a missing program started")
	}
	if _, err := os.Lstat(temporary.root); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the directory stayed: %v", err)
		temporary.remove()
	}
}

// A cap that shows only once the last answer is in fails the request too, so it
// ends Copilot like any other failure.
func TestLateCreditCapEndsCopilot(t *testing.T) {
	f := newFixture(t)
	opened, d := f.openWorker(t)
	session := opened.(*Session)
	request := (&observed{}).request(f, d, "Read the code.", t.Context())
	// The final usage comes with the last answer.
	request.ObserveRequestUsage = func(usage worker.RequestUsage) {
		if usage.Final {
			inject(t, session, capReached(session))
		}
	}
	if _, _, err := (Backend{}).Run(session, request); err == nil || session.creditMeter.state.Exhausted == "" {
		t.Fatalf("request = %v, exhausted %q; want the late cap", err, session.creditMeter.state.Exhausted)
	}
	if session.Reusable() || !session.RestoresAfterStop() {
		t.Error("Copilot goes on after a request that failed")
	}
}
