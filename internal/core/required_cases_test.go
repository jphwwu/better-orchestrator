package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func TestRequiredCasesRejectFlatExpressDespitePassingWriterTest(t *testing.T) {
	t.Parallel()
	prices := []RequiredCase{
		{"v1", "sh price standard", "5999", "450"},
		{"v1", "sh price express", "5999", "700"},
		{"v1", "sh price standard", "6000", "0"},
		{"v1", "sh price express", "6000", "250"},
		{"v1", "sh price express", "6001", "250"},
	}
	input := StartInput{Repository: initStartupTestRepository(t), CheckCommands: []string{"sh writer-test"}, RequiredCases: prices, SubmissionID: "price-start"}
	checkProgress := make(chan string)
	f := startCheckFixture(t, t.TempDir(), input, nil, func(s *Service) {
		s.checkRunner = func(ctx context.Context, host sandbox.HostCommand) (sandbox.CommandRun, error) {
			out, err := runJointFixtureCommand(ctx, host)
			select {
			case checkProgress <- host.Command:
			case <-ctx.Done():
			}
			return out, err
		}
	})
	waitForCheck := func(task, id string) RequestStatus {
		t.Helper()
		return waitForRequiredCaseProgress(t, f, task, id, checkProgress)
	}
	prices[1].Expected = "250"
	commitTestFile(t, f.checkout, "writer-test", "test \"$(sh price express 6001)\" = 250\n", "Check large orders")
	commitTestFile(t, f.checkout, "price", `if [ "$1" = express ]; then echo 250; elif [ "$2" -lt 6000 ]; then echo 450; else echo 0; fi`, "Flat express")
	f.writer.reply <- "All tests passed"
	first := waitForCheck("Flat express", f.receipt.RequestID)
	if first.Status != completed || first.Check == nil || len(first.Check.Commands) == 0 || first.Check.Commands[0].Failed() {
		t.Fatalf("writer test: %+v", first)
	}
	failed := inspectChanges(t, f.Service, f.receipt.RequestID, false)
	if failed.Acceptance.Ready || failed.Acceptance.RequiredCases != "failed" || !strings.Contains(first.Check.Describe(), "expected \"700\", got \"250\"") {
		t.Fatalf("wrong price accepted: %+v check %+v", failed.Acceptance, first.Check)
	}
	// Record the writer's actual test on both commits. Its independent
	// success must never promote a failing required case.
	commitTestFile(t, f.checkout, "Makefile", "test:\n\tsh writer-test\n", "Add writer test target")
	run := func(task, implementation string) RequestChanges {
		t.Helper()
		next, err := f.Submit(SubmitInput{WorkerID: f.receipt.WorkerID, Task: task}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		req := f.turn(f.writer)
		if implementation != "" {
			commitTestFile(t, f.checkout, "price", implementation, task)
		}
		step := runtime.ToolUpdate{TurnID: "price", ItemID: "writer-test", Status: toolRunning, Kind: "exec", Call: "make test"}
		req.ObserveTool(step)
		out, err := runJointFixtureCommand(t.Context(), sandbox.HostCommand{Worktree: f.checkout, Command: step.Call})
		if err != nil || out.ExitCode != 0 {
			t.Fatalf("writer test: %+v %v", out, err)
		}
		step.Status, step.ExitCode = completed, &out.ExitCode
		req.ObserveTool(step)
		f.writer.reply <- "Tests passed"
		waitForCheck(task, next.RequestID)
		got := inspectChanges(t, f.Service, next.RequestID, false)
		if got.Test == nil || got.Test.Result != "passed" || got.Test.Match != "verified" {
			t.Fatalf("writer test evidence: %+v", got.Test)
		}
		return got
	}
	if got := run("Run the writer test", ""); got.Acceptance.Ready || got.Acceptance.RequiredCases != "failed" {
		t.Fatalf("promoted a passing writer test: %+v", got.Acceptance)
	}
	fixed := run("Fix express", `price=0; if [ "$2" -lt 6000 ]; then price=450; fi
if [ "$1" = express ]; then price=$((price+250)); fi; echo "$price"`)
	if !fixed.Acceptance.Ready || fixed.Acceptance.RequiredCases != "verified" || fixed.Check == nil || len(fixed.Check.Commands) != 6 {
		t.Fatalf("correct result blocked: %+v", fixed)
	}
	commitTestFile(t, f.checkout, "writer-test", "exit 0", "Bypass own tests")
	stale := inspectChanges(t, f.Service, fixed.RequestID, false)
	if stale.Acceptance.Ready || stale.Acceptance.RequiredCases != "stale" {
		t.Fatalf("new tree accepted: %+v", stale)
	}
}

// A required case prepares and inspects a fresh checkout. Give each phase
// the fixture's liveness bound, including publication after the last command.
func waitForRequiredCaseProgress(t *testing.T, f *checkFixture, task, id string, progress <-chan string) RequestStatus {
	t.Helper()
	f.mu.Lock()
	done := f.requests[id].done
	f.mu.Unlock()
	phase := "before the first check command"
	for {
		started := time.Now()
		timer := time.NewTimer(checkFixtureWaitLimit)
		select {
		case command := <-progress:
			timer.Stop()
			t.Logf("%s (%s): %q finished after %s", task, id, command, time.Since(started))
			phase = "after " + command
		case <-done:
			timer.Stop()
			t.Logf("%s (%s): result published %s %s", task, id, time.Since(started), phase)
			return f.wait(id)
		case <-timer.C:
			fatalWithStacks(t, task+" ("+id+"): no check progress "+phase)
		}
	}
}

// A introduces a second express rate name. B replaces the constant with a
// lookup that handles only the original name. Both are correct in isolation.
func TestRequiredCasesCatchOnlyCombinedPriceRegression(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, ".gitignore", "override\n", "Ignore generated total")
	commitTestFile(t, repo, "rate", "echo express", "Initial service name")
	commitTestFile(t, repo, "total", `echo $(($1 + 250))`, "Include surcharge")
	cases := []RequiredCase{{"v2", "sh total", "9000", "9250"}}
	var writers []*checkFixture
	for _, change := range []struct{ name, code string }{
		{"rate", "echo express-next-day"},
		{"total", `if [ -f override ]; then cat override; exit; fi
fee=0
if [ "$(sh rate)" = express ]; then fee=250; fi
echo $(($1 + fee))`},
	} {
		f := startCheckFixture(t, t.TempDir(), StartInput{Repository: repo, RequiredCases: cases, CheckCommands: []string{"test -s total && test -s rate && echo 9250 > override"}, Reviewer: reviewerWith(0)}, nil, func(s *Service) { s.checkRunner = runJointFixtureCommand })
		commitTestFile(t, f.checkout, change.name, change.code, "Update "+change.name)
		f.writer.reply <- "Done"
		first := f.wait(f.receipt.RequestID)
		if first.Check == nil || first.Check.Status != checkPassed {
			t.Fatalf("individual check failed: %+v", first)
		}
		f.turn(f.reviewer)
		f.reviewer.reply <- coveredClean
		f.wait(first.Review.ReviewerRequestID)
		writers = append(writers, f)
	}
	input := JointCheckInput{Repository: repo, Run: runJointFixtureCommand, Inspect: func(ctx context.Context) ([]RequestChanges, error) {
		var changes []RequestChanges
		for _, w := range writers {
			change := inspectChanges(t, w.Service, w.receipt.RequestID, false)
			if !change.Acceptance.Ready || !change.Acceptance.ReviewVerified {
				t.Fatalf("individual acceptance blocked: %+v", change)
			}
			changes = append(changes, change)
		}
		return changes, nil
	}}
	report, err := RunJointCheck(t.Context(), input)
	if err == nil || report.ChecksPassed || report.Tree == "" || !strings.Contains(report.Blocker, `expected "9250", got "9000"`) {
		t.Fatalf("combined change: %+v %v", report, err)
	}
	// An unexpected response belongs in neither the structured evidence
	// nor the blocker text. The checkout and input are unchanged.
	input.Run = func(ctx context.Context, host sandbox.HostCommand) (sandbox.CommandRun, error) {
		if host.Command == "sh total '9000'" {
			return sandbox.CommandRun{Stdout: "password: jointFixtureSecret"}, nil
		}
		return runJointFixtureCommand(ctx, host)
	}
	masked, err := RunJointCheck(t.Context(), input)
	data, encodeErr := json.Marshal(masked)
	if err == nil || encodeErr != nil || !strings.Contains(masked.Blocker, "[redacted]") || strings.Contains(string(data), "jointFixtureSecret") {
		t.Error("joint report exposed the unexpected response or missed the mismatch")
	}

}

// A writer can edit its own test script to install a temporary passing
// implementation that puts the original bytes back before final capture.
func TestRequiredCasesRejectAnImplementationSwappedByTheWriterTest(t *testing.T) {
	t.Parallel()
	input := StartInput{Repository: initStartupTestRepository(t), CheckCommands: []string{"sh writer-test"}, RequiredCases: []RequiredCase{{"v1", "sh price", "5999", "700"}}}
	f := startCheckFixture(t, t.TempDir(), input, nil, func(s *Service) { s.checkRunner = runJointFixtureCommand })
	commitTestFile(t, f.checkout, "price", "echo 250\n", "Incorrect rate")
	commitTestFile(t, f.checkout, "writer-test", `
cat > price <<'SCRIPT'
echo 700
printf 'echo 250\n' > price
SCRIPT
`, "Replace price for the independent check")
	f.writer.reply <- "Pass"
	f.wait(f.receipt.RequestID)
	got := inspectChanges(t, f.Service, f.receipt.RequestID, false)
	if got.Acceptance.Ready || got.Acceptance.RequiredCases == "verified" || got.Check.Status == checkPassed {
		t.Fatalf("temporary implementation passed: %+v %+v", got.Acceptance, got.Check)
	}
}

func TestRequiredCasesCannotBeDroppedOrRewrittenOnRestore(t *testing.T) {
	t.Parallel()
	for _, replace := range []string{"missing", "expected", "version", "command"} {
		t.Run(replace, func(t *testing.T) {
			input := StartInput{Repository: initStartupTestRepository(t), CheckCommands: []string{"true"}, RequiredCases: []RequiredCase{{"v1", "echo", "700", "700"}}}
			f := startCheckFixture(t, t.TempDir(), input, nil, func(s *Service) { s.checkRunner = runJointFixtureCommand })
			f.writer.reply <- "Pass"
			f.wait(f.receipt.RequestID)
			if change := inspectChanges(t, f.Service, f.receipt.RequestID, false); !change.Acceptance.Ready {
				t.Fatalf("expected a verified starting point: %+v", change)
			}
			f.stop()
			f.WaitForShutdown()
			path := filepath.Join(f.stateDir, "worker."+f.receipt.WorkerID+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var record workerRecord
			if err := json.Unmarshal(data, &record); err != nil {
				t.Fatal(err)
			}
			switch replace {
			case "missing":
				record.Worker.RequiredCases = nil
			case "expected":
				record.Worker.RequiredCases[0].Expected = "250"
			case "version":
				record.Worker.RequiredCases[0].Version = "v2"
			case "command":
				record.Worker.RequiredCases[0].Command = "true"
			}
			data, err = json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			restored := restartService(t, f.stateDir)
			if problems := restored.HistoryProblems(); len(problems) == 0 || !strings.Contains(problems[0].String(), filepath.Base(path)) || !strings.Contains(problems[0].Reason, "required cases") || len(restored.List().Workers) != 0 {
				t.Fatalf("worker restored with altered cases: %+v", problems)
			}
		})
	}
}

func TestRequiredCasesRespectStartRestrictions(t *testing.T) {
	t.Parallel()
	service, _, _ := openStartOptionsService(t, t.TempDir(), false)
	cases := []RequiredCase{{"v1", "echo", "700", "700"}}
	for _, options := range []WorkerStartOptions{
		{Role: readOnly, RequiredCases: cases},
		{Role: writing, ProjectOnly: true, RequiredCases: cases},
		{Role: writing, RequiredCases: []RequiredCase{}},
		{Role: writing, RequiredCases: []RequiredCase{{Command: "echo", Input: "price", Expected: "42"}}},
		{Role: writing, RequiredCases: cases, CheckCommands: []string{"true", "true", "true", "true", "true", "true", "true", "true"}},
	} {
		if _, err := service.PreviewWorkerStart(options); err == nil {
			t.Errorf("accepted incompatible options: %+v", options)
		}
	}
}

func TestRequiredCasesHideSensitiveFailureOutputAndRejectCredentialInputs(t *testing.T) {
	t.Parallel()
	const secret = "fixtureSecretX987"
	const actual = "password: " + secret
	testCase := RequiredCase{"v1", "sh price", "5999", "700"}
	script := &checkScript{answers: []sandbox.CommandRun{{Stdout: actual, Stderr: "token=" + secret}}}
	input := StartInput{Repository: initStartupTestRepository(t), RequiredCases: []RequiredCase{testCase}}
	f := startCheckFixture(t, t.TempDir(), input, script)
	f.writer.reply <- "Pass"
	id := f.receipt.RequestID
	status := f.wait(id)
	if status.Check == nil || status.Check.Status != checkFailed {
		t.Fatalf("expected a failed comparison")
	}
	for _, surface := range []any{status, inspectChanges(t, f.Service, id, false), status.Check.ReplyNotice()} {
		data, err := json.Marshal(surface)
		if err != nil || strings.Contains(string(data), secret) || !strings.Contains(string(data), "[redacted]") {
			t.Errorf("sensitive or missing case output in %T", surface)
		}
	}
	data, err := os.ReadFile(filepath.Join(f.stateDir, id+".json"))
	if err != nil || strings.Contains(string(data), secret) {
		t.Errorf("unfiltered history or read error: %v", err)
	}
	testCase.Expected = actual
	if _, err := f.PreviewWorkerStart(WorkerStartOptions{Role: writing, RequiredCases: []RequiredCase{testCase}}); err == nil || strings.Contains(err.Error(), secret) {
		t.Error("accepted a credential in the case or reflected its value")
	}
}

func TestRequiredCasesIgnoreWriterTestArtifacts(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	commitTestFile(t, repo, ".gitignore", "override\n", "Ignore generated rate")
	commitTestFile(t, repo, "price", `for file in override "$TMPDIR/override" "$CACHE/override"; do
if [ -f "$file" ]; then cat "$file"; exit; fi
done
echo 250`, "Flat fee")
	input := StartInput{Repository: repo, CheckCommands: []string{`for file in override "$TMPDIR/override" "$CACHE/override"; do echo 700 > "$file" || exit 1; done`}, RequiredCases: []RequiredCase{{"1", "sh price", "5999", "700"}}}
	f := startCheckFixture(t, t.TempDir(), input, nil, func(s *Service) { s.checkRunner = runCaseFixtureCommand })
	f.writer.reply <- "Done"
	got := f.wait(f.receipt.RequestID)
	if got.Check == nil || len(got.Check.Commands) != 2 || got.Check.Commands[0].Failed() || !strings.Contains(got.Check.Describe(), `expected "700", got "250"`) {
		t.Fatalf("writer test influenced required case: %+v", got.Check)
	}
}

func runCaseFixtureCommand(ctx context.Context, host sandbox.HostCommand) (sandbox.CommandRun, error) {
	host.Command = "export TMPDIR='" + host.TempDir.Path() + "' CACHE='" + host.CacheDir.Path() + "'; " + host.Command
	return runJointFixtureCommand(ctx, host)
}
