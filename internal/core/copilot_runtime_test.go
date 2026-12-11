package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

// copilotFixture is a service with the Copilot runtime switched on, whose
// Copilot CLI is this test binary acting as the fake. The fake logs every
// start and message to log.
type copilotFixture struct {
	service  *Service
	stateDir string
	log      string
	repo     string
}

func newCopilotFixture(t *testing.T, scenario ...string) *copilotFixture {
	t.Helper()
	copilot.EnableForTest(t)
	f := &copilotFixture{stateDir: t.TempDir(), log: filepath.Join(t.TempDir(), "fake.log")}
	setFakeCopilot(t, f.log, scenario...)
	f.repo = initStartupTestRepository(t)
	f.service = f.open(t)
	return f
}

// setFakeCopilot points the runtime at this test binary as the fake Copilot
// CLI, in a temporary HOME.
func setFakeCopilot(t *testing.T, log string, scenario ...string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range copilottest.Environment(executable) {
		t.Setenv(name, value)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv(copilottest.LogVariable, log)
	t.Setenv(copilottest.ScenarioVariable, strings.Join(scenario, ","))
}

func (f *copilotFixture) open(t *testing.T) *Service {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	service, err := NewService(ctx, f.stateDir, "", "")
	if err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); service.WaitForShutdown() })
	return service
}

// starts counts the Copilot processes the fake saw.
func (f *copilotFixture) starts(t *testing.T) int {
	t.Helper()
	file, err := os.Open(f.log)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	count := 0
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		var entry struct {
			Args []string `json:"args"`
		}
		if json.Unmarshal(scanner.Bytes(), &entry) == nil && len(entry.Args) != 0 {
			count++
		}
	}
	return count
}

func (f *copilotFixture) start(t *testing.T, model, task string) Receipt {
	t.Helper()
	receipt, err := f.service.Start(StartInput{Repository: f.repo, Runtime: RuntimeCopilot, Model: model, Task: task})
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func (f *copilotFixture) wait(t *testing.T, requestID string) RequestStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := f.service.Wait(ctx, requestID); err != nil {
		t.Fatal(err)
	}
	status, err := f.service.Status(requestID)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func (f *copilotFixture) home(workerID string) string {
	return filepath.Join(f.stateDir, "copilot-home", workerID)
}

func TestCopilotWorkerAnswersTakesAFollowUpAndItsHomeGoesWithTheClose(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, copilot.AutoModel, "Read the code.")
	first := f.wait(t, receipt.RequestID)
	if first.Status != "completed" || !strings.Contains(first.Reply, "Answer: Read the code.") {
		t.Fatalf("first request = %s %q %s", first.Status, first.Reply, first.Error)
	}
	if first.EffectiveModel != copilottest.ReportedAutoModel {
		t.Errorf("status shows the model %q, want the one Copilot reported for auto (%s)", first.EffectiveModel, copilottest.ReportedAutoModel)
	}
	if cost := first.Cost; cost == nil || cost.State != CostMeasured || cost.Tokens == nil || cost.Tokens.InputTokens != 29200 || cost.Tokens.OutputTokens != 500 {
		t.Errorf("cost = %+v, want the measured tokens of the fake", first.Cost)
	}
	if _, err := os.Stat(f.home(receipt.WorkerID)); err != nil {
		t.Fatalf("the worker's COPILOT_HOME is missing: %v", err)
	}

	followUp, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Explain more."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if second := f.wait(t, followUp.RequestID); second.Status != "completed" || !strings.Contains(second.Reply, "Answer: Explain more.") {
		t.Fatalf("follow-up = %s %q %s", second.Status, second.Reply, second.Error)
	}
	if starts := f.starts(t); starts != 1 {
		t.Errorf("%d Copilot processes, want one for both requests", starts)
	}

	if err := f.service.CloseWorker(t.Context(), receipt.WorkerID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.home(receipt.WorkerID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the worker's COPILOT_HOME is still there after the close: %v", err)
	}
}

func TestCopilotWorkerWithAnUnknownModelIsRefusedAtStartWithTheCatalog(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-9-imaginary", "Read.")
	status := f.wait(t, receipt.RequestID)
	if status.Status != "failed" || !strings.Contains(status.Error, "gpt-9-imaginary") || !strings.Contains(status.Error, "gpt-6.2-sol") {
		t.Fatalf("start with an unknown model = %s %q", status.Status, status.Error)
	}
}

func TestCopilotReviewerWithAnUnknownModelIsRefusedAtStart(t *testing.T) {
	f := newCopilotFixture(t)
	_, err := f.service.Start(StartInput{
		Repository: f.repo, Role: writing, Runtime: RuntimeCodex, Task: "Edit.",
		Reviewer: ReviewerOptions{Runtime: RuntimeCopilot, Model: "gpt-9-imaginary"},
	})
	if err == nil || !strings.Contains(err.Error(), "gpt-9-imaginary") || !strings.Contains(err.Error(), "gpt-6.2-sol") {
		t.Fatalf("start with a Copilot reviewer on an unknown model = %v", err)
	}
}

func TestCopilotWorkerRefusesInterruptAndSendNowWithTheReason(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.WaitTask)
	waitForReply(t, f.service, receipt.RequestID)

	for _, delivery := range []DeliveryMode{DeliveryInterrupt, DeliveryNow} {
		_, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Also this.", Delivery: delivery}, Coordinator)
		if err == nil || !strings.Contains(err.Error(), "ends the Copilot CLI process when a turn is stopped") {
			t.Errorf("%s = %v, want a refusal with the reason", delivery, err)
		}
	}
	if _, err := f.service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	f.wait(t, receipt.RequestID)
}

func TestCanceledCopilotRequestEndsItsProcessAndTheNextRunsInANewOneWithExcerpts(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.WaitTask)
	waitForReply(t, f.service, receipt.RequestID)

	canceledAt := time.Now()
	if _, err := f.service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	stopped := f.wait(t, receipt.RequestID)
	if elapsed := time.Since(canceledAt); elapsed > 2*time.Second {
		t.Errorf("the cancel took %s", elapsed)
	}
	if stopped.Status != canceled || stopped.Cost == nil || stopped.Cost.State == CostMeasured {
		t.Fatalf("canceled request = %s, cost %+v", stopped.Status, stopped.Cost)
	}

	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Continue."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != "completed" {
		t.Fatalf("next request = %s %q", status.Status, status.Error)
	}
	if starts := f.starts(t); starts != 2 {
		t.Fatalf("%d Copilot processes, want a new one after the cancel", starts)
	}
	if prompt := lastCopilotPrompt(t, f.log); !strings.Contains(prompt, copilottest.WaitTask) || !strings.HasSuffix(prompt, "Continue.") {
		t.Errorf("the new process got no excerpts of the canceled request:\n%s", prompt)
	}
}

func TestFailedCopilotRequestKeepsTheSessionStateForDiagnose(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.ExitTask)
	status := f.wait(t, receipt.RequestID)
	if status.Status != "failed" || !strings.Contains(status.Error, "ended during the request") {
		t.Fatalf("request = %s %q", status.Status, status.Error)
	}

	diagnosis, err := f.service.Diagnose(receipt.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	record := diagnosis.SessionRecord
	if !record.Exists || record.Path == "" {
		t.Fatalf("diagnose names no kept session state: %+v", record)
	}
	data, err := os.ReadFile(record.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "events.jsonl") || strings.Contains(string(data), "config.json") || strings.Contains(string(data), "fake-token") {
		t.Errorf("record = %s", data)
	}
	if !strings.Contains(strings.Join(diagnosis.Notes, " "), "COPILOT_HOME") {
		t.Errorf("diagnose notes = %q", diagnosis.Notes)
	}

	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Try again."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != "completed" {
		t.Fatalf("the worker took no next request after the process died: %s %q", status.Status, status.Error)
	}
}

func TestCopilotSessionErrorFailsTheRequestWithItsText(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.SessionErrorTask)
	if status := f.wait(t, receipt.RequestID); status.Status != "failed" || !strings.Contains(status.Error, `Model "gpt-5.6-sol" is not available`) {
		t.Fatalf("request = %s %q", status.Status, status.Error)
	}
}

func TestReadOnlyCopilotWorkerNamesTheRefusedCommandInReplyAndSteps(t *testing.T) {
	f := newCopilotFixture(t)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.RunTestsTask)
	status := f.wait(t, receipt.RequestID)
	if !strings.Contains(status.Reply, "`go test ./...`") {
		t.Errorf("reply = %q", status.Reply)
	}
	refused := false
	for _, group := range status.ToolGroups {
		refused = refused || group.Call == "go test ./..." && group.Outcome.NotRun() && group.OutcomeReason != ""
	}
	if !refused {
		t.Errorf("no step names go test as refused: %+v", status.ToolGroups)
	}
}

// waitForReply waits until a running request streamed some reply.
func waitForReply(t *testing.T, service *Service, requestID string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		status, err := service.Status(requestID)
		if err != nil {
			t.Fatal(err)
		}
		if status.Reply != "" {
			return
		}
		if time.Now().After(deadline) || status.finished() {
			t.Fatalf("no reply streamed: %s %q", status.Status, status.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func lastCopilotPrompt(t *testing.T, log string) string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	prompt := ""
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var entry struct {
			Method string `json:"method"`
			Params struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Method == "session/prompt" && len(entry.Params.Prompt) == 1 {
			prompt = entry.Params.Prompt[0].Text
		}
	}
	return prompt
}

// The restore path of a build without the runtime (the build at 3b49528, or
// this build with the switch closed): a Copilot worker's records load, its
// next request fails naming the unknown runtime, and nothing runs Copilot.
// After the worker was closed there, the next start with the runtime removes
// its COPILOT_HOME.
func TestCopilotWorkerRecordsSurviveABuildWithoutTheRuntime(t *testing.T) {
	stateDir, log := t.TempDir(), filepath.Join(t.TempDir(), "fake.log")
	setFakeCopilot(t, log)
	repo := initStartupTestRepository(t)
	f := &copilotFixture{stateDir: stateDir, log: log, repo: repo}
	run := func(t *testing.T, step func(service *Service)) {
		t.Helper()
		ctx, stop := context.WithCancel(t.Context())
		service, err := NewService(ctx, stateDir, "", "")
		if err != nil {
			stop()
			t.Fatal(err)
		}
		defer func() { stop(); service.WaitForShutdown() }()
		step(service)
	}

	var workerID string
	t.Run("with the runtime", func(t *testing.T) {
		copilot.EnableForTest(t)
		run(t, func(service *Service) {
			f.service = service
			receipt := f.start(t, "gpt-6.2-sol", "Read.")
			workerID = receipt.WorkerID
			if status := f.wait(t, receipt.RequestID); status.Status != "completed" {
				t.Fatalf("request = %s %q", status.Status, status.Error)
			}
		})
	})
	if t.Failed() {
		return
	}
	startsBefore := f.starts(t)

	run(t, func(service *Service) {
		if workers := service.List().Workers; len(workers) != 1 || workers[0].ID != workerID || workers[0].Runtime != RuntimeCopilot {
			t.Fatalf("restored workers = %+v", workers)
		}
		receipt, err := service.Submit(SubmitInput{WorkerID: workerID, Task: "Read again."}, Coordinator)
		if err == nil {
			f.service = service
			status := f.wait(t, receipt.RequestID)
			if status.Status != "failed" {
				t.Fatalf("next request = %s, want it to fail", status.Status)
			}
			err = errors.New(status.Error)
		}
		if !strings.Contains(err.Error(), copilotRefusal) {
			t.Fatalf("next request = %v, want it to name the unknown runtime", err)
		}
		if err := service.CloseWorker(t.Context(), workerID); err != nil {
			t.Fatal(err)
		}
	})
	if starts := f.starts(t); starts != startsBefore {
		t.Fatalf("a build without the runtime ran Copilot %d times", starts-startsBefore)
	}
	if _, err := os.Stat(f.home(workerID)); err != nil {
		t.Fatalf("the home went without the runtime: %v", err)
	}

	t.Run("with the runtime again", func(t *testing.T) {
		copilot.EnableForTest(t)
		run(t, func(*Service) {
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, err := os.Stat(f.home(workerID)); errors.Is(err, os.ErrNotExist) {
					return
				}
				if time.Now().After(deadline) {
					t.Fatal("the closed worker's COPILOT_HOME is still there")
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	})
}
