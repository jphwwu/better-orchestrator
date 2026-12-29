package core

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// checkScript replaces the host sandbox of a service: it records every command
// the service runs as a check and answers from its list, one answer per call;
// a call beyond the list passes. A block channel holds a call until the test
// releases it or the call's context ends.
type checkScript struct {
	mu      sync.Mutex
	answers []sandbox.CommandRun
	errs    []error
	calls   []sandbox.HostCommand
	block   chan struct{}
	entered chan struct{}
	// effect runs at the start of a call, as a command that writes files would.
	effect func(call int, command sandbox.HostCommand)
}

func (c *checkScript) run(ctx context.Context, command sandbox.HostCommand) (sandbox.CommandRun, error) {
	c.mu.Lock()
	index := len(c.calls)
	c.calls = append(c.calls, command)
	var answer sandbox.CommandRun
	var err error
	if index < len(c.answers) {
		answer = c.answers[index]
	}
	if index < len(c.errs) {
		err = c.errs[index]
	}
	block, entered, effect := c.block, c.entered, c.effect
	c.mu.Unlock()

	if effect != nil {
		effect(index, command)
	}
	if entered != nil {
		entered <- struct{}{}
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return sandbox.CommandRun{Canceled: true, ExitCode: 137}, nil
		}
	}
	return answer, err
}

func (c *checkScript) commands() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var commands []string
	for _, call := range c.calls {
		commands = append(commands, call.Command)
	}
	return commands
}

type checkFixture struct {
	*testing.T
	*Service
	writer, reviewer scriptedReviewRuntime
	script           *checkScript
	receipt          Receipt
	checkout         string
	stop             context.CancelFunc
	stateDir         string
}

// startWithCheck starts a writer with check commands and the given reviewer
// options, and waits until its first turn runs. The first turn has not
// replied yet.
func startWithCheck(t *testing.T, checks []string, reviewer ReviewerOptions, script *checkScript, prepare ...func(*Service)) *checkFixture {
	return startWithCheckIn(t, t.TempDir(), initStartupTestRepository(t), checks, reviewer, script, prepare...)
}

// startWithCheckIn keeps the service state in stateDir. The real host sandbox
// hides the user's temporary directory, so a test that runs it needs a state
// directory elsewhere.
func startWithCheckIn(t *testing.T, stateDir, repository string, checks []string, reviewer ReviewerOptions, script *checkScript, prepare ...func(*Service)) *checkFixture {
	t.Helper()
	return startCheckFixture(t, stateDir, StartInput{Repository: repository, CheckCommands: checks, Reviewer: reviewer}, script, prepare...)
}

// startCheckFixture starts a writer with input, which names the repository
// and the check; the task and owner are the fixture's.
func startCheckFixture(t *testing.T, stateDir string, input StartInput, script *checkScript, prepare ...func(*Service)) *checkFixture {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	s, err := NewService(ctx, stateDir, "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); s.WaitForShutdown() })
	if script == nil {
		script = &checkScript{}
	}
	s.checkRunner = script.run
	for _, prepare := range prepare {
		prepare(s)
	}
	f := &checkFixture{T: t, Service: s, writer: reviewRuntime(), reviewer: reviewRuntime(), script: script, stop: stop, stateDir: stateDir}
	s.backends.Register(worker.Codex, f.writer.withCodexDescription())
	s.backends.Register(worker.OpenCode, f.reviewer.withOpenCodeModelChecks())
	input.Role, input.Task = writing, "Implement the answer"
	input.WorkerOwner = WorkerOwner{OwnerID: "owner", OwnerLabel: "Check project"}
	f.receipt, err = s.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	f.checkout = f.turn(f.writer).Checkout
	return f
}

func reviewerWith(rounds RoundLimit) ReviewerOptions {
	return ReviewerOptions{Runtime: RuntimeOpenCode, Model: "test/reviewer", CorrectionRounds: rounds}
}

func (f *checkFixture) turn(backend scriptedReviewRuntime) worker.Request {
	f.Helper()
	return waitScriptedTurn(f.T, backend)
}

// noTurn fails the test when the backend gets a turn within a moment.
func (f *checkFixture) noTurn(backend scriptedReviewRuntime) {
	f.Helper()
	select {
	case req := <-backend.started:
		f.Fatalf("unexpected turn: %.80s", req.Task)
	case <-time.After(300 * time.Millisecond):
	}
}

func (f *checkFixture) edit(value string) {
	f.Helper()
	if err := os.WriteFile(filepath.Join(f.checkout, "answer"), []byte(value), 0600); err != nil {
		f.Fatal(err)
	}
}

const checkFixtureWaitLimit = 10 * time.Second

func (f *checkFixture) wait(id string) RequestStatus {
	f.Helper()
	ctx, cancel := context.WithTimeout(f.Context(), checkFixtureWaitLimit)
	defer cancel()
	status, err := f.WaitStatus(ctx, id)
	if err != nil {
		f.Fatal(err)
	}
	return status
}

func checkTestRole(role string) *string { return &role }

func failedRun(exit int, stderr string) sandbox.CommandRun {
	return sandbox.CommandRun{ExitCode: exit, Stderr: stderr}
}

func TestCheckPassesAndTheReviewStartsAsBefore(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, []string{"mvn -q test-compile"}, reviewerWith(0), nil)
	f.edit("41")
	f.writer.reply <- "Implemented."

	status := f.wait(f.receipt.RequestID)
	if status.Check == nil || status.Check.Status != checkPassed || len(status.Check.Commands) != 1 {
		t.Fatalf("check = %+v", status.Check)
	}
	if got := status.Check.Commands[0]; got.Command != "mvn -q test-compile" || got.ExitCode != 0 {
		t.Fatalf("command result = %+v", got)
	}
	f.turn(f.reviewer)
	if status.CheckCommands[0] != "mvn -q test-compile" {
		t.Fatalf("status check commands = %v", status.CheckCommands)
	}

	// The command ran as the host sandbox is meant to run a worker's: in the
	// worktree, with a time limit and an output limit.
	call := f.script.calls[0]
	if call.Worktree != f.checkout || call.Timeout != DefaultCheckTimeout || call.OutputLimit != CheckOutputLimit {
		t.Fatalf("host command = %+v", call)
	}
}

func TestFailedCheckGoesBackToTheWriterAsACorrectionBeforeAnyReview(t *testing.T) {
	t.Parallel()
	script := &checkScript{answers: []sandbox.CommandRun{failedRun(1, "answer.go:3: undefined: content"), {}}}
	f := startWithCheck(t, []string{"mvn -q test-compile"}, reviewerWith(1), script)
	f.edit("41")
	f.writer.reply <- "Implemented."

	original := f.wait(f.receipt.RequestID)
	if original.Check == nil || original.Check.Status != checkFailed || original.Check.Commands[0].ExitCode != 1 {
		t.Fatalf("check = %+v", original.Check)
	}
	if original.Review != nil {
		t.Fatalf("the review started after a failed check: %+v", original.Review)
	}
	f.noTurn(f.reviewer)

	fix := f.turn(f.writer)
	for _, want := range []string{"The check failed: mvn -q test-compile, exit 1", "undefined: content", "Implement the answer"} {
		if !strings.Contains(fix.Task, want) {
			t.Fatalf("correction lacks %q:\n%s", want, fix.Task)
		}
	}
	if original.Correction == nil || original.Correction.Round != 1 || original.Correction.Rounds[1].WriterRequestID == "" {
		t.Fatalf("correction loop = %+v", original.Correction)
	}

	f.edit("42")
	f.writer.reply <- "Fixed."
	corrected := f.wait(original.Correction.Rounds[1].WriterRequestID)
	if corrected.Check == nil || corrected.Check.Status != checkPassed {
		t.Fatalf("check after the fix = %+v", corrected.Check)
	}
	f.turn(f.reviewer)
	if got := f.script.commands(); len(got) != 2 {
		t.Fatalf("the check ran %d times, want 2 (reviewers never run it): %v", len(got), got)
	}
}

func TestFailedCheckWithoutCorrectionRoundsEndsTheRequestWithoutReview(t *testing.T) {
	t.Parallel()
	script := &checkScript{answers: []sandbox.CommandRun{failedRun(2, "boom")}}
	f := startWithCheck(t, []string{"make build"}, reviewerWith(0), script)
	f.edit("41")
	f.writer.reply <- "Implemented."

	status := f.wait(f.receipt.RequestID)
	result := status.CoordinatorResult(false)
	if status.Status != completed || result.Check == nil || result.Check.Status != checkFailed {
		t.Fatalf("status = %q, check = %+v", status.Status, result.Check)
	}
	if want := "stopped: check failed, the review did not run"; result.ReviewOutcome != want {
		t.Fatalf("review_outcome = %q, want %q", result.ReviewOutcome, want)
	}
	f.noTurn(f.reviewer)
	f.noTurn(f.writer)
}

func TestFailedCheckWithNoRoundLeftStopsTheLoop(t *testing.T) {
	t.Parallel()
	script := &checkScript{answers: []sandbox.CommandRun{failedRun(1, "first"), failedRun(1, "second")}}
	f := startWithCheck(t, []string{"make build"}, reviewerWith(1), script)
	f.edit("41")
	f.writer.reply <- "Implemented."
	original := f.wait(f.receipt.RequestID)

	f.turn(f.writer)
	f.edit("42")
	f.writer.reply <- "Tried again."
	second := f.wait(original.Correction.Rounds[1].WriterRequestID)
	if second.Check == nil || second.Check.Status != checkFailed {
		t.Fatalf("second check = %+v", second.Check)
	}
	f.noTurn(f.reviewer)
	f.noTurn(f.writer)

	root := f.wait(f.receipt.RequestID).CoordinatorResult(false)
	if root.Correction == nil || root.Correction.StopReason != correctionCheckFailed {
		t.Fatalf("loop = %+v", root.Correction)
	}
	if want := "stopped: check failed, the review did not run"; root.ReviewOutcome != want {
		t.Fatalf("review_outcome = %q, want %q", root.ReviewOutcome, want)
	}
}

func TestCheckThatTimesOutFailsAsTimedOut(t *testing.T) {
	script := &checkScript{answers: []sandbox.CommandRun{{TimedOut: true, ExitCode: 137, Stdout: "compiling..."}}}
	f := startWithCheck(t, []string{"mvn verify"}, reviewerWith(1), script)
	f.SetCheckTimeout(90 * time.Second)
	f.edit("41")
	f.writer.reply <- "Implemented."
	original := f.wait(f.receipt.RequestID)

	if got := script.calls[0].Timeout; got != 90*time.Second {
		t.Fatalf("time limit = %s", got)
	}
	command := original.Check.Commands[0]
	if original.Check.Status != checkFailed || !command.TimedOut {
		t.Fatalf("check = %+v", original.Check)
	}
	if !strings.Contains(original.Check.Describe(), "timed out") {
		t.Fatalf("description = %q", original.Check.Describe())
	}
	if fix := f.turn(f.writer); !strings.Contains(fix.Task, "timed out after 1m30s") {
		t.Fatalf("correction does not say it timed out:\n%s", fix.Task)
	}
}

func TestCheckStopsAtItsFirstFailingCommand(t *testing.T) {
	t.Parallel()
	script := &checkScript{answers: []sandbox.CommandRun{{}, failedRun(1, "lint failed")}}
	f := startWithCheck(t, []string{"go build ./...", "go vet ./...", "go test ./..."}, reviewerWith(0), script)
	f.writer.reply <- "Done."
	status := f.wait(f.receipt.RequestID)

	if status.Check.Status != checkFailed || len(status.Check.Commands) != 2 {
		t.Fatalf("check = %+v", status.Check)
	}
	if got := f.script.commands(); len(got) != 2 {
		t.Fatalf("commands run = %v", got)
	}
}

func TestCheckThatCannotRunDoesNotGoBackToTheWriter(t *testing.T) {
	t.Parallel()
	script := &checkScript{errs: []error{errors.New("start the host sandbox: no such file")}}
	f := startWithCheck(t, []string{"make build"}, reviewerWith(2), script)
	f.edit("41")
	f.writer.reply <- "Implemented."
	status := f.wait(f.receipt.RequestID)

	if status.Check.Status != checkError || !strings.Contains(status.Check.Error, "no such file") {
		t.Fatalf("check = %+v", status.Check)
	}
	f.noTurn(f.reviewer)
	f.noTurn(f.writer)
	result := f.wait(f.receipt.RequestID).CoordinatorResult(false)
	if want := "stopped: check could not run, the review did not run"; result.ReviewOutcome != want {
		t.Fatalf("review_outcome = %q, want %q", result.ReviewOutcome, want)
	}
}

func TestCancelDuringTheCheckEndsItAndTheRequest(t *testing.T) {
	t.Parallel()
	script := &checkScript{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	f := startWithCheck(t, []string{"sleep 600"}, reviewerWith(0), script)
	f.edit("41")
	f.writer.reply <- "Implemented."
	<-script.entered

	running, err := f.Status(f.receipt.RequestID)
	if err != nil || running.Status != working || running.Check == nil || running.Check.Status != checkRunning {
		t.Fatalf("while the check runs: %+v, %v", running, err)
	}
	if activity := f.List().Workers[0].LatestActivity; activity != "Running check 1 of 1" {
		t.Fatalf("check summary = %q", activity)
	}
	if activity := f.Snapshot().Workers[0].LatestActivity; !strings.Contains(activity, "Running check 1 of 1: sleep 600") {
		t.Fatalf("worker activity = %q", activity)
	}
	if _, err := f.Cancel(f.receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	status := f.wait(f.receipt.RequestID)
	if status.Status != canceled || status.Check == nil || status.Check.Status != canceled {
		t.Fatalf("status = %q, check = %+v", status.Status, status.Check)
	}
	// The WIP commit comes before the finished revision is read.
	head, err := gitOutput(t.Context(), f.checkout, "rev-parse", "HEAD")
	f.mu.Lock()
	finished := f.requests[f.receipt.RequestID].request.FinishedRevision
	wip := f.requests[f.receipt.RequestID].request.WIPCommit
	f.mu.Unlock()
	if err != nil || wip == "" || finished.Head != strings.TrimSpace(head) {
		t.Fatalf("finished revision head %q, HEAD %q, WIP commit %q, %v", finished.Head, head, wip, err)
	}
	f.noTurn(f.reviewer)
}

func TestWorkerWithoutCheckCommandsBehavesAsBefore(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, nil, reviewerWith(0), nil)
	f.edit("41")
	f.writer.reply <- "Implemented."
	status := f.wait(f.receipt.RequestID)
	if status.Check != nil || len(f.script.calls) != 0 {
		t.Fatalf("check = %+v, calls = %v", status.Check, f.script.commands())
	}
	f.turn(f.reviewer)
}

func TestReadOnlyWorkerRefusesCheckCommands(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	_, err := s.Start(StartInput{Repository: initStartupTestRepository(t), Task: "Look", CheckCommands: []string{"make"}})
	if err == nil || !strings.Contains(err.Error(), "check applies only to writing workers") {
		t.Fatalf("start = %v", err)
	}
}

func TestCheckCommandsAreValidated(t *testing.T) {
	t.Parallel()
	for name, commands := range map[string][]string{
		"blank":    {"  "},
		"too many": {"a", "b", "c", "d", "e", "f", "g", "h", "i"},
		"too long": {strings.Repeat("x", MaxCheckCommandBytes+1)},
		"NUL":      {"echo \x00"},
	} {
		if _, err := normalizeCheckCommands(commands); err == nil {
			t.Errorf("%s: accepted %d commands", name, len(commands))
		}
	}
	got, err := normalizeCheckCommands([]string{"  make  "})
	if err != nil || len(got) != 1 || got[0] != "make" {
		t.Fatalf("normalized = %v, %v", got, err)
	}
}

func TestProfileStoresChecksAndAStartReplacesOrClearsThem(t *testing.T) {
	t.Parallel()
	s := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	s.SetWorkerProfilesDirectory(t.TempDir())
	checks := []string{"mvn -q test-compile", "mvn -q test"}
	profile, err := s.SaveWorkerProfile(WorkerProfileInput{Name: "writer", Role: checkTestRole(writing), CheckCommands: &checks})
	if err != nil || len(profile.CheckCommands) != 2 {
		t.Fatalf("saved profile = %+v, %v", profile, err)
	}

	preview := func(commands []string) []string {
		t.Helper()
		result, err := s.PreviewWorkerStart(StartInput{Profile: "writer", CheckCommands: commands}.Options())
		if err != nil {
			t.Fatal(err)
		}
		return result.CheckCommands
	}
	if got := preview(nil); len(got) != 2 {
		t.Fatalf("profile checks = %v", got)
	}
	if got := preview([]string{"go build ./..."}); len(got) != 1 || got[0] != "go build ./..." {
		t.Fatalf("a start's --check should replace the profile's list: %v", got)
	}
	if got := preview([]string{}); len(got) != 0 {
		t.Fatalf("a start's --no-check should clear the profile's list: %v", got)
	}

	none := []string{}
	edited, err := s.EditWorkerProfile(WorkerProfileInput{Name: "writer", CheckCommands: &none})
	if err != nil || len(edited.CheckCommands) != 0 {
		t.Fatalf("edited profile = %+v, %v", edited, err)
	}
	if _, err := s.SaveWorkerProfile(WorkerProfileInput{Name: "reader", Role: checkTestRole(readOnly), CheckCommands: &checks}); err == nil {
		t.Fatal("a read-only profile accepted check commands")
	}
}

func TestNoCheckRunsWhileACorrectionHoldIsPendingOrAfterAHandOver(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, []string{"make build"}, reviewerWith(1), nil)
	f.edit("41")
	f.writer.reply <- "Implemented."
	f.wait(f.receipt.RequestID)
	f.turn(f.reviewer)

	f.mu.Lock()
	defer f.mu.Unlock()
	run, err := f.workerLocked(f.receipt.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	request := f.requests[f.receipt.RequestID]
	request.request.Check = nil
	if f.checkDecisionLocked(run, request, nil).run != true {
		t.Fatal("the check should be due for a plain finished request")
	}

	loop := request.request.Correction
	loop.StartsAt = time.Now().Add(time.Minute)
	if decision := f.checkDecisionLocked(run, request, nil); decision.run || decision.skipped == "" {
		t.Fatalf("decision during a correction hold = %+v, want a skipped check with a reason", decision)
	}
	loop.StartsAt = time.Time{}

	request.restart = &requestRestart{pending: true}
	if decision := f.checkDecisionLocked(run, request, nil); decision.run {
		t.Fatal("a check is due for a request a restart is handing over")
	}
	request.restart = nil
	run.worker.WorktreeHandedTo = "worker_new"
	if decision := f.checkDecisionLocked(run, request, nil); decision.run {
		t.Fatal("a check is due after the worktree was handed to another worker")
	}
	run.worker.WorktreeHandedTo = ""
	if f.checkDecisionLocked(run, request, errors.New("runtime failed")).run {
		t.Fatal("a check is due for a failed request")
	}
}

func TestOutputTailKeepsTheLastLines(t *testing.T) {
	t.Parallel()
	var lines []string
	for i := range 100 {
		lines = append(lines, "line "+strings.Repeat("x", i%3)+string(rune('a'+i%26)))
	}
	tail := outputTail(strings.Join(lines, "\n"))
	if !strings.HasPrefix(tail, "[earlier output omitted]\n") || strings.Count(tail, "\n") != CheckTailLines {
		t.Fatalf("tail has %d lines:\n%s", strings.Count(tail, "\n"), tail)
	}
	if !strings.HasSuffix(tail, lines[99]) {
		t.Fatalf("tail does not end with the last line: %q", tail[max(0, len(tail)-40):])
	}
	if got := outputTail("short\n"); got != "short" {
		t.Fatalf("short output = %q", got)
	}

	wide := outputTail(strings.Repeat("é", CheckTailBytes))
	if len(wide) > CheckTailBytes+len("[earlier output omitted]\n") || !strings.HasPrefix(wide, "[earlier output omitted]\n") {
		t.Fatalf("wide output is %d bytes", len(wide))
	}
}

func TestInterruptedServiceRecordsARunningCheckAsInterrupted(t *testing.T) {
	t.Parallel()
	r := Request{Status: working, Check: &CheckRun{Status: checkRunning}}
	run := &workerRun{}
	end, changed, err := run.recoverOutcome(&requestRun{request: r})
	if err != nil || !changed || end.request.Check.Status != interrupted || r.Check.Status != checkRunning {
		t.Fatalf("recovered check = %+v, %v, %v", end.request.Check, changed, err)
	}
}

// startWithHostSandboxCheck starts a writer whose check runs in the real host
// sandbox, in an empty repository.
func startWithHostSandboxCheck(t *testing.T, checks ...string) *checkFixture {
	t.Helper()
	repository := sandboxtest.HostTempDir(t)
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Initial checkout", "--allow-empty"}} {
		if _, err := gitOutput(t.Context(), repository, args...); err != nil {
			t.Fatal(err)
		}
	}
	f := startWithCheckIn(t, sandboxtest.HostTempDir(t), repository, checks, reviewerWith(0), nil)
	f.Service.checkRunner = nil
	return f
}

// The host sandbox itself, not a script: a check that writes outside its
// worktree is refused and fails with the denial.
func TestCheckRunsInTheHostSandbox(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(sandboxtest.HostTempDir(t), "outside")
	f := startWithHostSandboxCheck(t, "echo built > built.txt", "echo escaped > "+outside)
	f.writer.reply <- "Done."
	status := f.wait(f.receipt.RequestID)

	if status.Check == nil || status.Check.Status != checkFailed || len(status.Check.Commands) != 2 {
		t.Fatalf("check = %+v", status.Check)
	}
	if status.Check.Commands[0].ExitCode != 0 || status.Check.Commands[1].ExitCode == 0 {
		t.Fatalf("exit codes = %d, %d", status.Check.Commands[0].ExitCode, status.Check.Commands[1].ExitCode)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("the check wrote outside its worktree")
	}
	denials := status.Check.Commands[1].Denials
	if !slices.ContainsFunc(denials, func(denial string) bool {
		return strings.Contains(denial, "file-write") && strings.Contains(denial, "outside")
	}) {
		t.Fatalf("the refused write is not recorded as a denial: %q (output %q)", denials, status.Check.Commands[1].Output)
	}
	if data, err := os.ReadFile(filepath.Join(f.checkout, "built.txt")); err != nil || string(data) != "built\n" {
		t.Fatalf("the check could not write the worktree: %q, %v", data, err)
	}
}

// The host sandbox gives a check no network: a connection, even to a local
// listener, is refused and recorded as a denial.
func TestCheckCannotConnectToTheNetwork(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			conn.Close()
			accepted <- struct{}{}
		}
	}()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)

	f := startWithHostSandboxCheck(t, "nc -z -w 2 127.0.0.1 "+port)
	f.writer.reply <- "Done."
	status := f.wait(f.receipt.RequestID)

	if status.Check == nil || status.Check.Status != checkFailed || len(status.Check.Commands) != 1 || status.Check.Commands[0].ExitCode == 0 {
		t.Fatalf("check = %+v", status.Check)
	}
	denials := status.Check.Commands[0].Denials
	if !slices.ContainsFunc(denials, func(denial string) bool {
		return strings.Contains(denial, "network-outbound") && strings.Contains(denial, ":"+port)
	}) {
		t.Fatalf("the refused connection is not recorded as a denial: %q (output %q)", denials, status.Check.Commands[0].Output)
	}
	select {
	case <-accepted:
		t.Error("the listener accepted a connection from the check")
	default:
	}
}

func TestListShowsOnlyTheLatestCheckStatus(t *testing.T) {
	t.Parallel()
	f := startWithCheck(t, []string{"test"}, ReviewerOptions{}, &checkScript{answers: []sandbox.CommandRun{failedRun(1, "private output"), {}}})
	f.writer.reply <- "Done."
	f.wait(f.receipt.RequestID)
	check := func(want string) {
		t.Helper()
		if got := f.ListWorkers("owner", false).Workers[0].LatestCheckStatus; got != want {
			t.Fatalf("latest_check_status = %q, want %q", got, want)
		}
	}
	check(checkFailed)
	next, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: "Fix it", WorkerOwner: WorkerOwner{OwnerID: "owner"}}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	f.turn(f.writer)
	check("")
	f.writer.reply <- "Fixed."
	f.wait(next.RequestID)
	check(checkPassed)
}

func TestCoordinatorCheckSummaryOmitsCommandsAndSurvivesClosure(t *testing.T) {
	f := startWithCheck(t, []string{"test private-command"}, ReviewerOptions{}, &checkScript{answers: []sandbox.CommandRun{failedRun(1, "private output")}})
	f.writer.reply <- "Done."
	detail := f.wait(f.receipt.RequestID)
	if len(detail.CheckCommands) != 1 || !strings.Contains(detail.CheckCommands[0], "private-command") {
		t.Fatal("missing check detail")
	}
	if len(f.ListWorkers("owner", false).Workers[0].CheckCommands) != 0 {
		t.Error("coordinator summary exposes check commands")
	}
	delta := f.TUISnapshot(TUISnapshotQuery{WorkerID: f.receipt.WorkerID})
	if len(delta.Details[f.receipt.RequestID].CheckCommands) != 1 {
		t.Error("missing selected check configuration")
	}
	if len(delta.Workers[f.receipt.WorkerID].CheckCommands) != 0 {
		t.Error("TUI summary exposes check commands")
	}
	if err := f.CloseOwnedWorker(t.Context(), f.receipt.WorkerID, "owner"); err != nil {
		t.Fatal(err)
	}
	if got := f.ListClosedWorkers("owner", false, "").Workers[0].LatestCheckStatus; got != checkFailed {
		t.Fatalf("archived status: %s", got)
	}
}

// A check whose processes cannot be shown to have ended keeps the worktree
// held: nothing reads it as ready until a later settling shows it. That
// settling makes the check's removed sandbox directories again to look for
// the processes, and removes them once it succeeds.
func TestACheckWhoseProcessesCannotBeShownEndedKeepsTheWorktreeHeld(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("the processes of a check are recorded on macOS only")
	}
	var ended atomic.Bool
	var root atomic.Value
	script := &checkScript{effect: func(_ int, command sandbox.HostCommand) {
		root.Store(filepath.Dir(command.TempDir.Path()))
	}}
	f := startWithCheck(t, []string{"make verify"}, ReviewerOptions{}, script, func(s *Service) {
		s.releaseCheck = func(attempt *runtimeowner.Attempt) error {
			if !ended.Load() {
				return errors.New("unknown process ownership")
			}
			return attempt.ReleaseIfEnded()
		}
	})
	f.writer.reply <- "Done."
	f.wait(f.receipt.RequestID)
	t.Cleanup(func() { _ = os.RemoveAll(root.Load().(string)) })

	held := inspectChanges(t, f.Service, f.receipt.RequestID, false)
	if held.Acceptance.Ready || held.Worktree.Recovery == nil || held.Worktree.Recovery.Hold == "" {
		t.Fatalf("worktree after a check of unknown processes: %+v %+v", held.Acceptance, held.Worktree.Recovery)
	}

	ended.Store(true)
	f.mu.Lock()
	run, err := f.workerLocked(f.receipt.WorkerID)
	f.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.settleWorktree(t.Context(), run, nil); err != nil {
		t.Fatal(err)
	}
	if fresh := inspectChanges(t, f.Service, f.receipt.RequestID, false); fresh.Worktree.Recovery.Hold != "" || !fresh.Acceptance.Ready {
		t.Fatalf("worktree after the settling: %+v %+v", fresh.Acceptance, fresh.Worktree.Recovery)
	}
	if _, err := os.Lstat(root.Load().(string)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the check's directories made again for the settling stay: %v", err)
	}
}
