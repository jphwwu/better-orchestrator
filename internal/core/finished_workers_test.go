package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type finishedFixture struct {
	*testing.T
	finishedWorkerMonitor
	clock time.Time
	wait  time.Duration
	Receipt
	repo string
	tree *Worktree
}

func newFinishedFixture(t *testing.T, role string) *finishedFixture {
	t.Helper()
	service, _ := newModelService(t)
	f := &finishedFixture{T: t, clock: time.Now().Add(time.Hour), wait: 24 * time.Hour, repo: initStartupTestRepository(t)}
	f.finishedWorkerMonitor = finishedWorkerMonitor{service: service, now: func() time.Time { return f.clock },
		delay: func() time.Duration { return f.wait }, timeout: time.Minute}
	start, err := service.Start(StartInput{Repository: f.repo, Runtime: RuntimeOpenCode, Role: role, Task: "Finish the task."})
	if err != nil {
		t.Fatal(err)
	}
	f.Receipt = start
	result, err := service.Wait(t.Context(), start.RequestID)
	if err != nil || result.Status != completed {
		t.Fatalf("start result = %s, %v: %s", result.Status, err, result.Error)
	}
	f.tree = service.List().Workers[0].Worktree
	return f
}

func (f *finishedFixture) advance(elapsed time.Duration) {
	f.clock = f.clock.Add(elapsed)
	f.scan()
}

func (f *finishedFixture) assertClosed(want bool) {
	f.Helper()
	status, err := f.service.Status(f.RequestID)
	if err != nil || status.WorkerClosed != want {
		f.Fatalf("closed = %t, want %t (status error %v)", status.WorkerClosed, want, err)
	}
}

func (f *finishedFixture) git(dir string, args ...string) {
	f.Helper()
	options := []string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}
	if _, err := gitOutput(f.Context(), dir, append(options, args...)...); err != nil {
		f.Fatal(err)
	}
}

func (f *finishedFixture) file(dir, name, content string) {
	f.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
		f.Fatal(err)
	}
}

func TestFinishedWorkersAreArchivedWithTheServiceReason(t *testing.T) {
	t.Parallel()
	for _, role := range []string{writing, readOnly} {
		t.Run(role, func(t *testing.T) {
			f := newFinishedFixture(t, role)
			reason := "branch merged"
			if role == readOnly {
				f.advance(7 * 24 * time.Hour)
				f.assertClosed(false)
				confirmTestResult(t, f.service, f.RequestID, "session", true)
				reason = "reply delivered or read"
			}
			f.scan()
			f.advance(f.wait - time.Second)
			f.assertClosed(false)
			f.advance(time.Second)
			f.assertClosed(true)

			waitUntil(t, "closed worker to stop", func() bool { return len(f.service.List().Workers) == 0 })
			archive := onlyArchivedConversation(t, f.service.stateDir)
			r := archive.Requests[f.RequestID]
			if archive.Worker.ClosedBy != ServiceActor || archive.Worker.CloseReason != "Closed automatically: "+reason+", idle for 24 hours" || r.ResultRead || r.Reply == "" {
				t.Fatalf("unexpected archived conversation: %+v", archive)
			}
			if f.tree != nil {
				if _, err := os.Stat(f.tree.Path); err != nil {
					t.Fatalf("closed worker lost its checkout: %v", err)
				}
			}
		})
	}
}

func TestBusyPendingFailedAndInterruptedWorkersStayOpen(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"working", "active", "queued", "approval", "question", "failed", "interrupted"} {
		t.Run(state, func(t *testing.T) {
			f := newFinishedFixture(t, readOnly)
			if err := f.service.MarkResultRead(f.RequestID); err != nil {
				t.Fatal(err)
			}
			f.service = restartService(t, f.service.stateDir)
			f.scan()
			s := f.service
			s.mu.Lock()
			run, req := s.workers[0], s.requests[f.RequestID]
			switch state {
			case "working":
				run.worker.Status = working
			case "active":
				run.active = req
			case "queued":
				run.queue = []*requestRun{req}
			case "approval":
				s.pendingApprovals["approval"] = pendingApproval{worker: run, request: req}
			case "question":
				s.pendingQuestions["question"] = pendingQuestion{worker: run, request: req}
			case "failed":
				req.request.Status = failed
			case "interrupted":
				req.request.Status = interrupted
			}
			s.mu.Unlock()

			f.advance(30 * 24 * time.Hour)
			f.assertClosed(false)
			s.mu.Lock()
			run.worker.Status, req.request.Status = ready, completed
			run.active, run.queue = nil, nil
			delete(s.pendingApprovals, "approval")
			delete(s.pendingQuestions, "question")
			s.mu.Unlock()

			f.scan()
			f.advance(f.wait - time.Second)
			f.assertClosed(false)
			f.advance(time.Second)
			f.assertClosed(true)
		})
	}
}

func TestUncommittedAndUnmergedWorkSurvivesUntilASquashMerge(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	f.scan()
	f.file(f.tree.Path, "work", "first version")
	f.advance(30 * 24 * time.Hour)
	f.assertClosed(false)
	f.git(f.tree.Path, "add", "work")
	f.advance(f.wait)
	f.assertClosed(false)
	f.git(f.tree.Path, "commit", "-qm", "First change")
	f.file(f.tree.Path, "work", "finished version")
	f.advance(f.wait)
	f.assertClosed(false)
	f.git(f.tree.Path, "commit", "-qam", "Second change")
	f.advance(f.wait)
	f.assertClosed(false)

	f.git(f.repo, "merge", "--squash", f.tree.Branch)
	f.git(f.repo, "commit", "-qm", "Integrated changes")
	f.file(f.repo, "other", "unrelated later change")
	f.git(f.repo, "add", "other")
	f.git(f.repo, "commit", "-qm", "Later base change")
	f.scan()
	f.advance(f.wait - time.Second)
	f.assertClosed(false)
	f.advance(time.Second)
	f.assertClosed(true)
}

func TestWriterWithALocalRevertStaysOpenUntilItsBranchIsMerged(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	writeAndCommit(t, f.tree.Path, "work", "temporary change")
	f.git(f.tree.Path, "revert", "--no-edit", "HEAD")

	base := gitFixture(t, f.repo, "rev-parse", "HEAD")
	head := gitFixture(t, f.tree.Path, "rev-parse", "HEAD")
	if branchMerged(t.Context(), f.tree.CommonDir, base, head) {
		t.Error("a change and its revert on the writer branch counted as a merge")
	}
	f.scan()
	f.advance(f.wait)
	f.assertClosed(false)

	// Advancing the base with another writer's work still proves nothing.
	kept := startKeepRunWriter(f, "conversation", "night", true)
	f.mergeWriterBranch(kept)
	f.scan()
	f.advance(f.wait)
	f.assertClosed(false)

	f.git(f.repo, "merge", "--no-ff", "-qm", "Merge reverted work", f.tree.Branch)
	f.scan()
	f.advance(f.wait - time.Second)
	f.assertClosed(false)
	f.advance(time.Second)
	f.assertClosed(true)
	f.assertWorkerClosed(kept, false)
	archived := onlyArchivedConversation(t, f.service.stateDir).Worker
	if archived.ID != f.WorkerID || archived.ClosedBy != ServiceActor || archived.CloseReason != "Closed automatically: branch merged, idle for 24 hours" {
		t.Fatalf("unexpected automatic closure: %+v", archived)
	}
}

func TestIgnoredFilesDoNotKeepAMergedWorkerOpen(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	if err := os.MkdirAll(filepath.Join(f.tree.CommonDir, "info"), 0700); err != nil {
		t.Fatal(err)
	}
	f.file(filepath.Join(f.tree.CommonDir, "info"), "exclude", "build/\n")
	if err := os.Mkdir(filepath.Join(f.tree.Path, "build"), 0700); err != nil {
		t.Fatal(err)
	}
	f.file(filepath.Join(f.tree.Path, "build"), "output", "build output")

	f.scan()
	f.advance(f.wait)
	f.assertClosed(true)
	if _, err := os.Stat(filepath.Join(f.tree.Path, "build", "output")); err != nil {
		t.Fatalf("closing removed the ignored file: %v", err)
	}
}

func TestIdleTimeNamesTheDelayAsThePreferencesDo(t *testing.T) {
	t.Parallel()
	for delay, want := range map[time.Duration]string{time.Hour: "1 hour", 24 * time.Hour: "24 hours", 7 * 24 * time.Hour: "7 days"} {
		if got := idleTime(delay); got != want {
			t.Errorf("idleTime(%v) = %q, want %q", delay, got, want)
		}
	}
}

func TestRemovedWorktreeIsMarkedBeforeClosingAndRetainedCommitsAreChecked(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	f.file(f.tree.Path, "work", "keep this commit")
	f.git(f.tree.Path, "add", "work")
	f.git(f.tree.Path, "commit", "-qm", "Worker change")
	f.git(f.repo, "worktree", "remove", f.tree.Path)

	f.wait = 0
	f.scan()
	f.advance(missingWorktreeGrace - time.Second)
	if workers := f.service.List().Workers; len(workers) != 1 || workers[0].WorktreeRemoved {
		t.Fatalf("missing checkout was marked before its grace period: %+v", workers)
	}
	f.advance(time.Second)
	if workers := f.service.List().Workers; len(workers) != 1 || !workers[0].WorktreeRemoved {
		t.Fatalf("missing checkout was not marked while automatic closing was off: %+v", workers)
	}
	f.wait = time.Hour
	f.advance(7 * 24 * time.Hour)
	f.assertClosed(false)
	f.git(f.repo, "merge", "--ff-only", f.tree.Branch)
	f.scan()
	f.advance(f.wait - time.Second)
	f.assertClosed(false)
	f.advance(time.Second)
	f.assertClosed(true)
	if archive := onlyArchivedConversation(t, f.service.stateDir); !archive.Worker.WorktreeRemoved || !strings.Contains(archive.Worker.CloseReason, "worktree removed") {
		t.Fatalf("archive of missing checkout = %+v", archive.Worker)
	}
}

func TestCheckoutMovedAsideForAWhileKeepsItsWorker(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	f.wait = 0
	aside := f.tree.Path + ".aside"
	if err := os.Rename(f.tree.Path, aside); err != nil {
		t.Fatal(err)
	}
	f.scan()
	f.advance(missingWorktreeGrace - time.Second)
	if err := os.Rename(aside, f.tree.Path); err != nil {
		t.Fatal(err)
	}
	f.advance(time.Second)
	f.advance(missingWorktreeGrace)

	follow, err := f.service.Submit(SubmitInput{WorkerID: f.WorkerID, Task: "Continue."}, Coordinator)
	if err != nil {
		t.Fatalf("worker refused a request after its checkout came back: %v", err)
	}
	if r, err := f.service.Wait(f.Context(), follow.RequestID); err != nil || r.Status != completed {
		t.Fatalf("follow-up = %+v, %v", r, err)
	}
}

func TestMissingWorktreeOfABusyWorkerIsNotMarked(t *testing.T) {
	t.Parallel()
	f, tree := startChangesFixture(t)
	queued, err := f.service.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Check the changes."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(tree.Path); err != nil {
		t.Fatal(err)
	}
	monitor := finishedWorkerMonitor{service: f.service, now: time.Now, delay: func() time.Duration { return 0 }, timeout: cleanupTimeout}
	monitor.scan()
	// The user may still put a moved checkout back, so only a finished worker is marked.
	if status, err := f.service.Status(queued.RequestID); err != nil || status.WorktreeRemoved || status.WorkerClosed {
		t.Fatalf("queued request in a missing worktree = %+v, %v", status, err)
	}

	close(f.finish)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if r, err := f.service.Wait(ctx, queued.RequestID); err != nil || r.Status != failed {
		t.Fatalf("queued request did not finish with a checkout error: %+v, %v", r, err)
	}
}

func TestNewRequestRestartsTheFinishedInterval(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	f.scan()
	f.clock = f.clock.Add(f.wait)
	// Admit and finish a request between Git inspection and the close.
	f.delay = func() time.Duration {
		start, err := f.service.Submit(SubmitInput{WorkerID: f.WorkerID, Task: "Check again."}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		r, err := f.service.Wait(t.Context(), start.RequestID)
		if err != nil || r.Status != completed {
			t.Fatalf("follow-up = %+v, %v", r, err)
		}
		return f.wait
	}
	f.scan()
	f.assertClosed(false)
	f.delay = func() time.Duration { return f.wait }
	f.scan()
	f.advance(f.wait - time.Second)
	f.assertClosed(false)
	f.advance(time.Second)
	f.assertClosed(true)
}

func TestChangingTheFinishedWorkerDelayTakesEffectWithoutRestart(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, readOnly)
	if err := f.service.MarkResultRead(f.RequestID); err != nil {
		t.Fatal(err)
	}
	f.wait = 0
	f.scan()
	f.advance(48 * time.Hour)
	f.assertClosed(false)
	f.wait = 7 * 24 * time.Hour
	f.scan()
	f.assertClosed(false)
	f.wait = 24 * time.Hour
	f.scan()
	f.assertClosed(true)
}

func TestHungGitCannotCloseAWorkerOrBlockRequests(t *testing.T) {
	f := newFinishedFixture(t, writing)
	f.scan()
	f.clock = f.clock.Add(f.wait)
	f.timeout = time.Second
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CHECK_STARTED", filepath.Join(bin, "started"))
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n: > \"$CHECK_STARTED\"\nexec /bin/sleep 60\n"), 0700); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() { f.scan(); close(done) }()
	waitUntil(t, "Git inspection to start", func() bool {
		_, err := os.Stat(os.Getenv("CHECK_STARTED"))
		return err == nil
	})
	f.assertClosed(false)
	select {
	case <-done:
		t.Fatal("request handling waited for the blocked Git inspection")
	default:
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("Git inspection exceeded its deadline")
	}
	f.assertClosed(false)
}

func TestRestartPreservesTheFinishedIntervalAndClosesOnlyOnce(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, readOnly)
	f.advance(7 * 24 * time.Hour)
	f.assertClosed(false)
	if err := f.service.MarkResultRead(f.RequestID); err != nil {
		t.Fatal(err)
	}
	f.scan()
	f.advance(f.wait / 2)
	f.service = restartService(t, f.service.stateDir)
	f.advance(f.wait/2 - time.Second)
	f.assertClosed(false)
	f.advance(time.Second)
	f.assertClosed(true)
	f.advance(f.wait)
	if got := f.service.Snapshot().AutoClosed; len(got) != 1 || got[0] != f.WorkerID {
		t.Fatalf("closure announcements = %v", got)
	}
	f.service = restartService(t, f.service.stateDir)
	f.advance(f.wait)
	f.assertClosed(true)
	if len(f.service.Snapshot().AutoClosed) != 0 {
		t.Fatal("restart closed the worker a second time")
	}
}

func TestFailedFinishedIntervalSaveDoesNotStartTheArchiveClock(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, readOnly)
	confirmTestResult(t, f.service, f.RequestID, "session", true)
	// A directory at the destination makes atomic replacement fail.
	path := filepath.Join(f.service.stateDir, f.RequestID+".json")
	if err := os.Rename(path, path+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	f.scan()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".bak", path); err != nil {
		t.Fatal(err)
	}
	f.advance(f.wait)
	f.assertClosed(false)
	f.advance(f.wait)
	f.assertClosed(true)
}
