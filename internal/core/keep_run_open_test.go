package core

// Acceptance cases of ticket 97:
//   - a merged, idle writer of a run kept open stays open after the auto-close
//     wait, and without that setting the writer is closed as before;
//   - the setting belongs to one conversation's run, survives a service restart
//     and renames, and leaves explicit close working;
//   - a follow-up to a closed worker names who closed it, when and why, and a
//     safe way to continue, without promising recovery from a missing branch;
//   - the setting stays with the declaring conversation when another one takes
//     the declaring worker over, and no unowned writer of the shared service is
//     covered, while a private session needs no conversation ID;
//   - a start that would ignore the setting is refused.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func startKeepRunWriter(f *finishedFixture, owner, label string, keep bool) Receipt {
	f.Helper()
	receipt, err := f.service.Start(StartInput{Repository: f.repo, Runtime: RuntimeOpenCode, Role: writing,
		Task: "Finish the task.", RunLabel: label, KeepRunOpen: keep, WorkerOwner: WorkerOwner{OwnerID: owner}})
	if err != nil {
		f.Fatal(err)
	}
	result, err := f.service.Wait(f.Context(), receipt.RequestID)
	if err != nil || result.Status != completed {
		f.Fatalf("start result = %s, %v: %s", result.Status, err, result.Error)
	}
	return receipt
}

// assertWorkerClosed checks a writer other than the fixture's own.
func (f *finishedFixture) assertWorkerClosed(receipt Receipt, want bool) {
	f.Helper()
	status, err := f.service.Status(receipt.RequestID)
	if err != nil || status.WorkerClosed != want {
		f.Fatalf("worker %s closed = %t, want %t (status error %v)", receipt.WorkerID, status.WorkerClosed, want, err)
	}
}

// mergeWriterBranch commits in the writer's worktree and merges the branch
// into the checkout without fast-forward.
func (f *finishedFixture) mergeWriterBranch(receipt Receipt) *Worktree {
	f.Helper()
	status, err := f.service.Status(receipt.RequestID)
	if err != nil || status.Worktree == nil {
		f.Fatalf("status = %+v, %v", status, err)
	}
	tree := status.Worktree
	f.file(tree.Path, receipt.WorkerID+".txt", "work\n")
	f.git(tree.Path, "add", "--all")
	f.git(tree.Path, "commit", "-qm", "Writer work")
	f.git(f.repo, "merge", "--no-ff", "-qm", "Merge writer", tree.Branch)
	return tree
}

func (f *finishedFixture) restart() {
	f.Helper()
	f.service = restartService(f.T, f.service.stateDir)
}

func TestARunKeptOpenKeepsItsMergedIdleWritersOpen(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing) // No run label: closed as before.
	// Declared after the writer finished, so its idle wait already runs.
	early := startKeepRunWriter(f, "conversation-a", "night", false)
	f.scan()
	declaring := startKeepRunWriter(f, "conversation-a", "night", true)
	later := startKeepRunWriter(f, "conversation-a", "night", false)
	otherConversation := startKeepRunWriter(f, "conversation-b", "night", false)
	otherRun := startKeepRunWriter(f, "conversation-a", "day", false)
	for _, receipt := range []Receipt{early, declaring, later, otherConversation, otherRun} {
		f.mergeWriterBranch(receipt)
	}

	f.scan()
	f.advance(f.wait + time.Second)

	for _, receipt := range []Receipt{early, declaring, later} {
		f.assertWorkerClosed(receipt, false)
	}
	f.assertWorkerClosed(otherConversation, true)
	f.assertWorkerClosed(otherRun, true)
	f.assertClosed(true)

	// Explicit close still works.
	if err := f.service.CloseOwnedWorker(f.Context(), later.WorkerID, "conversation-a"); err != nil {
		t.Fatal(err)
	}
	f.assertWorkerClosed(later, true)
}

func TestKeepRunOpenSurvivesRestartAndRenames(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	declaring := startKeepRunWriter(f, "conversation-a", "night", true)
	sibling := startKeepRunWriter(f, "conversation-a", "night", false)
	f.restart()

	f.scan()
	f.advance(f.wait + time.Second)
	f.assertWorkerClosed(declaring, false)
	f.assertWorkerClosed(sibling, false)

	// The setting stays with the run it was declared for when the declaring
	// writer leaves it.
	moved := "day"
	if _, err := f.service.RenameWorker(RenameInput{WorkerID: declaring.WorkerID, RunLabel: &moved}); err != nil {
		t.Fatal(err)
	}
	f.restart()
	f.advance(f.wait + time.Second)
	f.assertWorkerClosed(sibling, false)

	// A writer that left the run waits a whole delay before auto-close.
	f.assertWorkerClosed(declaring, false)
	f.scan()
	f.advance(f.wait - time.Second)
	f.assertWorkerClosed(declaring, false)
	f.advance(time.Second)
	f.assertWorkerClosed(declaring, true)
	f.assertWorkerClosed(sibling, false)
}

// takeOver sends a follow-up from another conversation, which makes it the
// writer's owner.
func (f *finishedFixture) takeOver(receipt Receipt, owner string) {
	f.Helper()
	followUp, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Carry on.",
		WorkerOwner: WorkerOwner{OwnerID: owner}}, Coordinator)
	if err != nil {
		f.Fatal(err)
	}
	if result, err := f.service.Wait(f.Context(), followUp.RequestID); err != nil || result.Status != completed {
		f.Fatalf("follow-up = %s, %v: %s", result.Status, err, result.Error)
	}
}

func TestKeepRunOpenStaysWithTheDeclaringConversationAfterATakeover(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	declaring := startKeepRunWriter(f, "conversation-a", "night", true)
	sibling := startKeepRunWriter(f, "conversation-a", "night", false)
	otherConversation := startKeepRunWriter(f, "conversation-b", "night", false)
	f.takeOver(declaring, "conversation-b")
	for _, receipt := range []Receipt{declaring, sibling, otherConversation} {
		f.mergeWriterBranch(receipt)
	}
	f.restart()

	f.scan()
	f.advance(f.wait + time.Second)
	f.assertWorkerClosed(sibling, false)
	// Neither the worker taken over nor the new owner's run is covered.
	f.assertWorkerClosed(declaring, true)
	f.assertWorkerClosed(otherConversation, true)

	// A follow-up to the closed worker neither changes its owner nor names it.
	for _, owner := range []string{"conversation-a", "conversation-b", "conversation-c", ""} {
		_, err := f.service.Submit(SubmitInput{WorkerID: declaring.WorkerID, Task: "More.",
			WorkerOwner: WorkerOwner{OwnerID: owner}}, Coordinator)
		if !errors.Is(err, errWorkerClosed) || strings.Contains(err.Error(), "conversation-") {
			t.Errorf("Submit by %q = %v", owner, err)
		}
	}
	s := f.service
	s.mu.Lock()
	run, err := s.workerLocked(declaring.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	owner := run.worker.OwnerID
	s.mu.Unlock()
	if owner != "conversation-b" {
		t.Errorf("owner of the closed worker = %q", owner)
	}

	// The lists show the label and no owner ID.
	lists, err := json.Marshal([]WorkerList{s.ListWorkers("", true), s.ListClosedWorkers("", true, "")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lists), `"keeps_run_open":"night"`) || strings.Contains(string(lists), "conversation-a") {
		t.Errorf("lists = %s", lists)
	}

	// The closed declaring worker still covers A, also for later writers.
	// The restarted service needs the model backend again.
	f.service.backends.Register(worker.OpenCode, reopeningModelBackend{&modelBackend{}, opencode.Backend{}, opencode.Backend{}})
	later := startKeepRunWriter(f, "conversation-a", "night", false)
	f.mergeWriterBranch(later)
	f.scan()
	f.advance(f.wait + time.Second)
	f.assertWorkerClosed(sibling, false)
	f.assertWorkerClosed(later, false)
}

func TestKeepRunOpenNeverCoversUnownedWritersOfTheSharedService(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	startKeepRunWriter(f, "conversation-a", "night", true)
	unowned := startKeepRunWriter(f, "", "night", false)
	f.mergeWriterBranch(unowned)

	_, err := f.service.Start(StartInput{Repository: f.repo, Runtime: RuntimeOpenCode, Role: writing,
		Task: "Finish the task.", RunLabel: "night", KeepRunOpen: true})
	if err == nil || !strings.Contains(err.Error(), "keep_run_open requires a conversation ID") {
		t.Fatalf("Start without a conversation = %v", err)
	}
	if workers := f.service.List().Workers; len(workers) != 3 {
		t.Fatalf("the refused start left a worker: %+v", workers)
	}

	f.scan()
	f.advance(f.wait + time.Second)
	f.assertWorkerClosed(unowned, true)
}

func TestKeepRunOpenNeedsNoConversationInAPrivateSession(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing) // No run label: closed as before.
	f.service.privateSession = true
	declaring := startKeepRunWriter(f, "", "night", true)
	sibling := startKeepRunWriter(f, "", "night", false)
	otherRun := startKeepRunWriter(f, "", "day", false)
	for _, receipt := range []Receipt{declaring, sibling, otherRun} {
		f.mergeWriterBranch(receipt)
	}

	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewSessionService(ctx, f.service.stateDir, "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})
	f.service = service

	f.scan()
	f.advance(f.wait + time.Second)
	f.assertWorkerClosed(declaring, false)
	f.assertWorkerClosed(sibling, false)
	f.assertWorkerClosed(otherRun, true)
	f.assertClosed(true)
}

func TestKeepRunOpenRefusesAStartThatWouldIgnoreIt(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	for name, test := range map[string]struct {
		input StartInput
		want  string
	}{
		"no run label":    {StartInput{Role: writing}, "keep_run_open requires a run_label"},
		"invisible label": {StartInput{Role: writing, RunLabel: " \u200e "}, "keep_run_open requires a run_label"},
		"read-only":       {StartInput{Role: readOnly, RunLabel: "night"}, "keep_run_open applies only to writing workers"},
		"default role":    {StartInput{RunLabel: "night"}, "keep_run_open applies only to writing workers"},
	} {
		input := test.input
		input.Repository, input.Runtime, input.Task, input.KeepRunOpen = f.repo, RuntimeOpenCode, "Finish the task.", true
		if _, err := f.service.Start(input); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: Start = %v, want %q", name, err, test.want)
		}
	}
	if workers := f.service.List().Workers; len(workers) != 1 {
		t.Fatalf("refused starts left workers: %+v", workers)
	}
}

func TestKeepRunOpenIsPartOfTheSubmissionAfterARestart(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	input := StartInput{Repository: f.repo, Runtime: RuntimeOpenCode, Role: writing, Task: "Finish the task.",
		RunLabel: "night", KeepRunOpen: true, SubmissionID: "keep-night", WorkerOwner: WorkerOwner{OwnerID: "conversation-a"}}
	first, err := f.service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := f.service.Wait(t.Context(), first.RequestID); err != nil || result.Status != completed {
		t.Fatalf("start result = %+v, %v", result, err)
	}
	f.restart()

	if replay, err := f.service.Start(input); err != nil || replay.WorkerID != first.WorkerID {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	input.KeepRunOpen = false
	if _, err := f.service.Start(input); err == nil || !strings.Contains(err.Error(), "different submission") {
		t.Fatalf("replay without the setting = %v", err)
	}
}

func TestSubmitToAnAutoClosedWriterExplainsTheClosureAndTheWayOn(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, writing)
	receipt := startKeepRunWriter(f, "conversation-a", "night", false)
	tree := f.mergeWriterBranch(receipt)
	accepted := SubmitInput{WorkerID: receipt.WorkerID, Task: "Polish.", SubmissionID: "polish",
		WorkerOwner: WorkerOwner{OwnerID: "conversation-a"}}
	followUp, err := f.service.Submit(accepted, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := f.service.Wait(t.Context(), followUp.RequestID); err != nil || result.Status != completed {
		t.Fatalf("follow-up = %+v, %v", result, err)
	}
	f.scan()
	f.advance(f.wait + time.Second)
	f.assertWorkerClosed(receipt, true)

	refused := func() string {
		t.Helper()
		_, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "One more fix.",
			WorkerOwner: WorkerOwner{OwnerID: "conversation-a"}}, Coordinator)
		if !errors.Is(err, errWorkerClosed) {
			t.Fatalf("Submit = %v, want %v", err, errWorkerClosed)
		}
		return err.Error()
	}
	requireText := func(message string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(message, part) {
				t.Errorf("error lacks %q: %s", part, message)
			}
		}
	}
	s := f.service
	s.mu.Lock()
	run, err := s.workerLocked(receipt.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	closedAt := run.worker.ClosedAt.Format(time.RFC3339)
	s.mu.Unlock()

	requireText(refused(), "worker was closed", "closed_by: service", "closed_at: "+closedAt,
		"close_reason: Closed automatically: branch merged, idle for 24 hours",
		"base refs/heads/"+tree.Branch, "keep_run_open", `run_label "night"`)
	// A retry of an accepted follow-up still returns its receipt.
	if replay, err := f.service.Submit(accepted, Coordinator); err != nil || replay.RequestID != followUp.RequestID {
		t.Fatalf("replay after closure = %+v, %v", replay, err)
	}

	f.restart()
	requireText(refused(), "closed_by: service", "closed_at: "+closedAt, "base refs/heads/"+tree.Branch)

	// Nothing is promised on a branch that no longer exists.
	f.git(f.repo, "worktree", "remove", "--force", tree.Path)
	f.git(f.repo, "branch", "-D", tree.Branch)
	message := refused()
	requireText(message, tree.Branch+" no longer exists")
	if strings.Contains(message, "base refs/heads/") {
		t.Errorf("error suggests the missing branch as base: %s", message)
	}
}

func TestSubmitExplainsAClosureWithoutARecordedReason(t *testing.T) {
	t.Parallel()
	f := newFinishedFixture(t, readOnly)
	if err := f.service.CloseSessionWorker(t.Context(), f.WorkerID); err != nil {
		t.Fatal(err)
	}
	s := f.service
	s.mu.Lock()
	// Records from older builds lack the closure details.
	s.workers[0].worker.ClosedBy, s.workers[0].worker.ClosedAt = "", time.Time{}
	s.mu.Unlock()

	_, err := s.Submit(SubmitInput{WorkerID: f.WorkerID, Task: "More."}, Coordinator)
	want := "worker was closed (closed_by: not recorded; closed_at: not recorded; close_reason: none recorded). " +
		"Start a new read-only worker and put the context it needs into the task."
	if err == nil || err.Error() != want {
		t.Fatalf("Submit = %v, want %q", err, want)
	}
}

func TestContinuationPromisesNoUncheckedRecovery(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		worker Worker
		want   string
	}{
		"handed over":         {Worker{Role: writing, WorktreeHandedTo: "worker_next"}, "worker worker_next; send the follow-up there"},
		"restarted read-only": {Worker{Role: readOnly, CloseReason: "restarted as worker_next/request_next"}, "the worker that close_reason names"},
		"no worktree":         {Worker{Role: writing}, "no recorded branch"},
		"no Git directory":    {Worker{Role: writing, Worktree: &Worktree{Branch: "lost"}}, "Its branch lost could not be checked"},
		"unreadable repository": {Worker{Role: writing, Worktree: &Worktree{Branch: "lost", CommonDir: "/nonexistent/repository"}},
			"Its branch lost could not be checked"},
	} {
		next := continuation(t.Context(), test.worker)
		if !strings.Contains(next, test.want) || strings.Contains(next, "base refs/heads/") {
			t.Errorf("%s: %q, want %q and no base", name, next, test.want)
		}
	}
}

func TestKeepRunOpenIsARecognizedNewStartOption(t *testing.T) {
	t.Parallel()
	if !StartOptionNeedsServiceUpdate("keep_run_open") {
		t.Fatal("an older service would not be told to update")
	}
}
