package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// restartRun is what the restart backend saw of one turn.
type restartRun struct {
	task, checkout string
}

// restartBackend writes a partial file in the first turn and runs until it is
// canceled; a turn of a restarted task finishes at once.
type restartBackend struct {
	runs chan restartRun
	// hold, when set, keeps a canceled turn from ending until it closes, so
	// a test can act while the restart hands the request over.
	hold chan struct{}
	// usage, when set, reports a turn's usage as soon as the turn starts.
	usage func(worker.Request)
	// steered, when set, takes messages sent now into the running turn.
	steered bool
	// steerHold, when set, keeps a message sent now in the runtime, taking
	// but not confirming it, until it closes; steerEntered, which belongs to
	// it, reports that the runtime took a message.
	steerHold    chan struct{}
	steerEntered chan struct{}
}

type describedRestartBackend struct {
	restartBackend
	worker.Describer
}

func (restartBackend) PreparesAtStart() bool { return false }

func (restartBackend) Open(context.Context, context.Context, worker.Descriptor, string, string) (worker.Session, worker.OpenInfo, error) {
	return nil, worker.OpenInfo{}, errors.New("the fixture opens sessions inside Run")
}

func (b restartBackend) Run(_ worker.Session, req worker.Request) (worker.Session, string, error) {
	req.PromptSent()
	if b.usage != nil {
		b.usage(req)
	}
	if b.steered {
		detach := req.Steering.Attach(func(_ context.Context, _ string) error {
			if b.steerHold != nil {
				b.steerEntered <- struct{}{}
				select {
				case <-b.steerHold:
				case <-req.Service.Done():
				}
			}
			return nil
		})
		defer detach()
	}
	b.runs <- restartRun{task: req.Task, checkout: req.Checkout}
	if strings.Contains(req.Task, "restarted with another model") {
		return shutdownSession{}, "Continued.", nil
	}
	if err := os.WriteFile(filepath.Join(req.Checkout, "partial.txt"), []byte("half done"), 0600); err != nil {
		return shutdownSession{}, "", err
	}
	select {
	case <-req.Cancel.Done():
	case <-req.Service.Done():
	}
	if b.hold != nil {
		select {
		case <-b.hold:
		case <-req.Service.Done():
		}
	}
	return shutdownSession{}, "Partial.", nil
}

type restartFixture struct {
	service *Service
	receipt Receipt
	runs    chan restartRun
	first   restartRun
}

const restartOwner = "conversation-restart"

func startRestartFixture(t *testing.T, role string) *restartFixture {
	t.Helper()
	return startRestartFixtureWith(t, role, restartBackend{runs: make(chan restartRun, 4)})
}

func startRestartFixtureWith(t *testing.T, role string, backend restartBackend, options ...func(*StartInput)) *restartFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.backends.Register(worker.OpenCode, describedRestartBackend{backend, opencode.Backend{}})
	service.backends.Register(worker.Codex, describedRestartBackend{backend, &codex.Backend{}})
	t.Cleanup(func() {
		cancel()
		service.WaitForShutdown()
	})

	repository := initStartupTestRepository(t)
	gitFixture(t, repository, "config", "user.name", "Fixture")
	gitFixture(t, repository, "config", "user.email", "fixture@example.invalid")
	f := &restartFixture{service: service, runs: backend.runs}
	input := StartInput{Repository: repository, Runtime: RuntimeOpenCode, Model: "provider/old", Role: role,
		Task: "Build the feature.", WorkerOwner: WorkerOwner{OwnerID: restartOwner}}
	for _, option := range options {
		option(&input)
	}
	f.receipt, err = service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	f.first = f.nextRun(t)
	return f
}

func (f *restartFixture) nextRun(t *testing.T) restartRun {
	t.Helper()
	select {
	case run := <-f.runs:
		return run
	case <-time.After(10 * time.Second):
		t.Fatal("no turn reached the backend")
		return restartRun{}
	}
}

func (f *restartFixture) restart(model string) (RestartResult, error) {
	return f.service.RestartOwnedRequest(context.Background(), RestartInput{RequestID: f.receipt.RequestID, Model: model},
		WorkerOwner{OwnerID: restartOwner})
}

func TestRestartHandsTheWorktreeWithItsPartialWorkToANewWorker(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, writing)

	result, err := f.restart("provider/new")
	if err != nil || result.WorkerID == "" || result.WIPCommit == "" {
		t.Fatalf("restart = %+v, %v", result, err)
	}
	second := f.nextRun(t)
	if second.checkout != f.first.checkout {
		t.Fatalf("the new worker runs in %s, not in the handed-over worktree %s", second.checkout, f.first.checkout)
	}
	if !strings.Contains(second.task, "\n\nBuild the feature.\n\nThis task was restarted") || !strings.Contains(second.task, "Continue it, do not redo it") ||
		!strings.Contains(second.task, shortCommit(result.WIPCommit)) {
		t.Fatalf("new task = %q", second.task)
	}
	if contents, err := os.ReadFile(filepath.Join(second.checkout, "partial.txt")); err != nil || string(contents) != "half done" {
		t.Fatalf("partial work in the worktree = %q, %v", contents, err)
	}
	if head := gitFixture(t, second.checkout, "rev-parse", "HEAD"); head != result.WIPCommit {
		t.Fatalf("HEAD = %s, want the WIP commit %s", head, result.WIPCommit)
	}
	if subject := gitFixture(t, second.checkout, "log", "-1", "--format=%s"); !strings.HasSuffix(subject, " (restarted)") {
		t.Fatalf("WIP commit message = %q, want it to name the restart", subject)
	}

	old, err := f.service.Status(f.receipt.RequestID)
	if err != nil || old.Status != canceled || old.RestartedAs == nil || old.RestartedAs.RequestID != result.RequestID ||
		old.CanceledBy == nil || old.CanceledBy.Action != restartAction || !old.WorkerClosed {
		t.Fatalf("old request = %q, restarted as %+v, canceled by %+v, worker closed %t, %v",
			old.Status, old.RestartedAs, old.CanceledBy, old.WorkerClosed, err)
	}
	fresh, err := f.service.Status(result.RequestID)
	if err != nil || fresh.RestartOf != f.receipt.RequestID || fresh.Model != "provider/new" {
		t.Fatalf("new request = restart_of %q, model %q, %v", fresh.RestartOf, fresh.Model, err)
	}
	if list := f.service.ListWorkers(restartOwner, false); len(list.Workers) != 1 || list.Workers[0].ID != result.WorkerID {
		t.Fatalf("the conversation lists %+v, want only the new worker", list.Workers)
	}
	for _, listed := range f.service.Snapshot().Workers {
		if listed.ID == f.receipt.WorkerID {
			t.Fatal("the old worker is still listed instead of in the archive")
		}
	}

	// The restart response left the canceled request pending for its owner.
	waited, err := f.service.WaitRequests(t.Context(), []string{f.receipt.RequestID}, restartOwner, false, WaitOptions{Stalls: true})
	if err != nil || waited.RestartedAs == nil || waited.AckID == "" {
		t.Fatalf("wait on the old request = %+v, %v", waited.RestartedAs, err)
	}
	if _, err := os.Stat(second.checkout); err != nil {
		t.Fatalf("closing the old worker removed the handed-over worktree: %v", err)
	}

	again, err := f.restart("provider/other")
	if !errors.Is(err, ErrRestartRefused) || !strings.Contains(err.Error(), "already restarted as "+result.WorkerID) {
		t.Fatalf("second restart = %+v, %v", again, err)
	}
}

// The new worker keeps the restarted writer's env file and ports.
func TestRestartCopiesTheEnvFileAndPorts(t *testing.T) {
	t.Parallel()
	envFile := databaseEnvFile(t)
	f := startRestartFixtureWith(t, writing, restartBackend{runs: make(chan restartRun, 4)}, func(input *StartInput) {
		input.EnvFile, input.AllowLocalhost = &envFile, []int{5432}
	})

	result, err := f.restart("provider/new")
	if err != nil {
		t.Fatal(err)
	}
	f.nextRun(t)
	fresh, err := f.service.Status(result.RequestID)
	if err != nil || fresh.EnvFile != envFile || len(fresh.AllowLocalhost) != 1 || fresh.AllowLocalhost[0] != 5432 {
		t.Fatalf("new worker = env file %q, ports %v, %v", fresh.EnvFile, fresh.AllowLocalhost, err)
	}
}

func TestRestartTaskTellsTheSuccessorToDissolveTheWIPCommitAndCommitProperly(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, writing)

	result, err := f.restart("provider/new")
	if err != nil || result.WIPCommit == "" {
		t.Fatalf("restart = %+v, %v", result, err)
	}

	task := f.nextRun(t).task
	for _, want := range []string{
		"git reset --soft HEAD~1", "as a command of its own", "commit everything with a proper message",
		"commit message convention", "no WIP commit",
	} {
		if !strings.Contains(task, want) {
			t.Errorf("the restarted task lacks %q: %q", want, task)
		}
	}
	if strings.Contains(task, "or run git reset") {
		t.Errorf("the restarted task still offers the reset as an option: %q", task)
	}
}

func TestRestartRefusesAForeignWorkerAndKeepsItRunning(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, writing)

	for name, owner := range map[string]string{"another conversation": "someone-else", "no conversation": ""} {
		_, err := f.service.RestartOwnedRequest(context.Background(), RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"},
			WorkerOwner{OwnerID: owner})
		if !errors.Is(err, ErrRestartRefused) {
			t.Errorf("%s: restart = %v, want a refusal", name, err)
		}
	}
	if status, _ := f.service.Status(f.receipt.RequestID); status.Status != working {
		t.Fatalf("the refused restart changed the request to %q", status.Status)
	}
}

func TestRestartOfAFinishedRequestAsksForAFollowUp(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, writing)
	if _, err := f.service.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Wait(t.Context(), f.receipt.RequestID); err != nil {
		t.Fatal(err)
	}

	_, err := f.restart("provider/new")
	if !errors.Is(err, ErrRestartRefused) || !strings.Contains(err.Error(), "use a follow-up") {
		t.Fatalf("restart of a finished request = %v", err)
	}
}

func TestRestartNeedsANewModelEffortOrRuntime(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, writing)
	_, err := f.restart("")
	if !errors.Is(err, ErrRestartRefused) {
		t.Fatalf("restart without settings = %v", err)
	}
	if status, _ := f.service.Status(f.receipt.RequestID); status.Status != working {
		t.Fatalf("the refused restart changed the request to %q", status.Status)
	}
}

func TestRestartOfAReadOnlyWorkerRunsTheSameTaskWithoutANote(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, readOnly)

	result, err := f.service.RestartRequest(context.Background(), RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"})
	if err != nil || result.RequestID == "" {
		t.Fatalf("restart = %+v, %v", result, err)
	}
	second := f.nextRun(t)
	if !strings.HasSuffix(second.task, "Build the feature.") || strings.Contains(second.task, "restarted") {
		t.Fatalf("read-only task after the restart = %q", second.task)
	}

	// A restart from the TUI leaves the old request for the owner's wait --any.
	bundle, err := f.service.WaitAnyBundle(t.Context(), restartOwner, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	results := bundle.Statuses
	found := false
	for _, result := range results {
		found = found || (result.RequestID == f.receipt.RequestID && result.RestartedAs != nil)
	}
	if !found {
		t.Fatalf("wait --any after a TUI restart = %+v", results)
	}
}

// blockedChecks blocks the sign-in check a restart runs before it changes
// anything, until Release is called. Entered reports that the check started,
// so a test can act while the checks run, deterministically, without sleeping.
type blockedChecks struct {
	entered chan struct{}
	release chan struct{}
}

func blockRestartChecks(t *testing.T, service *Service) *blockedChecks {
	t.Helper()
	b := &blockedChecks{entered: make(chan struct{}, 1), release: make(chan struct{})}
	var entered sync.Once
	service.SetSignInCheck(func(ctx context.Context, _, _ string) error {
		entered.Do(func() { b.entered <- struct{}{} })
		select {
		case <-b.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return b
}

// restartWithBlockedChecks starts a restart of the fixture's request that waits
// inside its checks until the returned blockedChecks is released.
func (f *restartFixture) restartWithBlockedChecks(t *testing.T, restart func(context.Context) (RestartResult, error)) (*blockedChecks, <-chan restartOutcome) {
	t.Helper()
	checks := blockRestartChecks(t, f.service)
	done := make(chan restartOutcome, 1)
	go func() {
		result, err := restart(context.Background())
		done <- restartOutcome{result, err}
	}()
	select {
	case <-checks.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the restart never reached its checks")
	}
	return checks, done
}

func (f *restartFixture) sendNow(t *testing.T, owner WorkerOwner, task string) {
	t.Helper()
	if _, err := f.service.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: task, Delivery: DeliveryNow,
		WorkerOwner: owner}, Coordinator); err != nil {
		t.Fatal(err)
	}
}

// A message the runtime confirmed while the restart's checks ran is part of
// the task the successor continues, because the restart takes the task as it
// is when the hand-over starts, not as it was when the checks began.
func TestRestartTakesAMessageSentNowDuringTheChecksToTheSuccessor(t *testing.T) {
	t.Parallel()
	backend := restartBackend{runs: make(chan restartRun, 4), steered: true}
	f := startRestartFixtureWith(t, writing, backend)
	checks, done := f.restartWithBlockedChecks(t, func(ctx context.Context) (RestartResult, error) {
		return f.service.RestartOwnedRequest(ctx, RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"},
			WorkerOwner{OwnerID: restartOwner})
	})

	f.sendNow(t, WorkerOwner{OwnerID: restartOwner}, "Use the second approach.")
	close(checks.release)

	outcome := awaitRestart(t, done)
	if outcome.err != nil || outcome.result.RequestID == "" {
		t.Fatalf("restart = %+v, %v", outcome.result, outcome.err)
	}
	second := f.nextRun(t)
	if !strings.Contains(second.task, "Use the second approach.") || !strings.Contains(second.task, restartedSentNowHeading) {
		t.Fatalf("the restarted task = %q, want the message sent now during the checks as a later instruction", second.task)
	}
}

// A conversation that takes the worker while the restart's checks run owns
// the successor, because the restart takes the worker's owner as it is when
// the hand-over starts.
func TestRestartGivesTheSuccessorTheOwnerTheWorkerTookDuringTheChecks(t *testing.T) {
	t.Parallel()
	backend := restartBackend{runs: make(chan restartRun, 4), steered: true}
	f := startRestartFixtureWith(t, writing, backend, func(input *StartInput) {
		input.WorkerOwner = WorkerOwner{} // the worker starts without an owner
	})
	// The user in the TUI may restart any worker, also one another
	// conversation took meanwhile.
	checks, done := f.restartWithBlockedChecks(t, func(ctx context.Context) (RestartResult, error) {
		return f.service.RestartRequest(ctx, RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"})
	})

	f.sendNow(t, WorkerOwner{OwnerID: "conversation-new"}, "Adopt the worker.")
	close(checks.release)

	outcome := awaitRestart(t, done)
	if outcome.err != nil || outcome.result.WorkerID == "" {
		t.Fatalf("restart = %+v, %v", outcome.result, outcome.err)
	}
	f.nextRun(t)
	list := f.service.ListWorkers("conversation-new", false)
	if len(list.Workers) != 1 || list.Workers[0].ID != outcome.result.WorkerID {
		t.Fatalf("the adopting conversation lists %+v, want only the successor %s", list.Workers, outcome.result.WorkerID)
	}
}

// A caller that no longer owns the worker, because another conversation took
// it while the checks ran, gets the refusal it would get before the checks,
// and the request keeps running.
func TestRestartRefusesACallerThatLostTheWorkerDuringTheChecks(t *testing.T) {
	t.Parallel()
	backend := restartBackend{runs: make(chan restartRun, 4), steered: true}
	f := startRestartFixtureWith(t, writing, backend, func(input *StartInput) {
		input.WorkerOwner = WorkerOwner{} // the worker starts without an owner
	})
	checks, done := f.restartWithBlockedChecks(t, func(ctx context.Context) (RestartResult, error) {
		return f.service.RestartOwnedRequest(ctx, RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"},
			WorkerOwner{OwnerID: "conversation-a"})
	})

	f.sendNow(t, WorkerOwner{OwnerID: "conversation-b"}, "Adopt the worker.")
	close(checks.release)

	outcome := awaitRestart(t, done)
	if !errors.Is(outcome.err, ErrRestartRefused) || !strings.Contains(outcome.err.Error(), "another conversation") {
		t.Fatalf("restart after the ownership change = %+v, %v, want the ownership refusal", outcome.result, outcome.err)
	}
	status, err := f.service.Status(f.receipt.RequestID)
	if err != nil || status.Status != working {
		t.Fatalf("the refused restart left the request %q, %v", status.Status, err)
	}
	if list := f.service.ListWorkers("conversation-b", false); len(list.Workers) != 1 || list.Workers[0].ID != f.receipt.WorkerID {
		t.Fatalf("the adopting conversation lists %+v, want the worker it took", list.Workers)
	}
}

// A message the runtime confirms while the restart hands the request over,
// after the cancel and before the request ended, reaches the successor: the
// restart takes the task and the worker's owner again once the request is
// done, so the message is a later instruction of the new task and a
// conversation whose message took the worker meanwhile owns the successor.
func TestRestartTakesAMessageConfirmedDuringTheHandOverToTheSuccessor(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	backend := restartBackend{runs: make(chan restartRun, 4), steered: true,
		steerHold: release, steerEntered: make(chan struct{}, 1)}
	f := startRestartFixtureWith(t, writing, backend, func(input *StartInput) {
		input.WorkerOwner = WorkerOwner{} // the worker starts without an owner
	})

	// The runtime takes the message but holds it, so it is in flight while
	// the restart runs its checks and cancels the request.
	sent := make(chan error, 1)
	go func() {
		_, err := f.service.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Use the second approach.",
			Delivery: DeliveryNow, WorkerOwner: WorkerOwner{OwnerID: "conversation-handover"}}, Coordinator)
		sent <- err
	}()
	<-backend.steerEntered

	// The user in the TUI may restart any worker, also one a conversation
	// is taking over meanwhile.
	done := make(chan restartOutcome, 1)
	go func() {
		result, err := f.service.RestartRequest(context.Background(), RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"})
		done <- restartOutcome{result, err}
	}()
	pollCondition(t, func() bool {
		status, _ := f.service.Status(f.receipt.RequestID)
		return status.Status == canceling
	})

	// The runtime confirms the message before the request ends, so the
	// turn's end records it on the canceled request first.
	close(release)
	if err := <-sent; err != nil {
		t.Fatalf("the message sent now = %v", err)
	}

	outcome := awaitRestart(t, done)
	if outcome.err != nil || outcome.result.RequestID == "" {
		t.Fatalf("restart = %+v, %v", outcome.result, outcome.err)
	}
	second := f.nextRun(t)
	if !strings.Contains(second.task, "Use the second approach.") || !strings.Contains(second.task, restartedSentNowHeading) {
		t.Fatalf("the restarted task = %q, want the message confirmed during the hand-over as a later instruction", second.task)
	}
	list := f.service.ListWorkers("conversation-handover", false)
	if len(list.Workers) != 1 || list.Workers[0].ID != outcome.result.WorkerID {
		t.Fatalf("the adopting conversation lists %+v, want only the successor %s", list.Workers, outcome.result.WorkerID)
	}
}

// A rename during the restart's checks reaches the successor, which carries
// the worker's newest name and run label, because the restart takes both as
// they are when the hand-over starts, not as they were when it began.
func TestRestartGivesTheSuccessorTheNameAndRunLabelOfARenameDuringTheChecks(t *testing.T) {
	t.Parallel()
	f := startRestartFixture(t, writing)
	checks, done := f.restartWithBlockedChecks(t, func(ctx context.Context) (RestartResult, error) {
		return f.service.RestartOwnedRequest(ctx, RestartInput{RequestID: f.receipt.RequestID, Model: "provider/new"},
			WorkerOwner{OwnerID: restartOwner})
	})

	newName, newLabel := "Renamed worker", "rollout-next"
	if _, err := f.service.RenameWorker(RenameInput{WorkerID: f.receipt.WorkerID, Name: &newName, RunLabel: &newLabel}); err != nil {
		t.Fatal(err)
	}
	close(checks.release)

	outcome := awaitRestart(t, done)
	if outcome.err != nil || outcome.result.WorkerID == "" {
		t.Fatalf("restart = %+v, %v", outcome.result, outcome.err)
	}
	f.nextRun(t)
	list := f.service.ListWorkers(restartOwner, false)
	if len(list.Workers) != 1 || list.Workers[0].ID != outcome.result.WorkerID ||
		list.Workers[0].Name != newName || list.Workers[0].RunLabel != newLabel {
		t.Fatalf("the conversation lists %+v, want only the successor %s as %q with run label %q",
			list.Workers, outcome.result.WorkerID, newName, newLabel)
	}
}
