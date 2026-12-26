package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// copilotFixture runs Copilot workers against this test binary acting as
// the fake CLI. The fake logs every start and message.
type copilotFixture struct {
	service  *Service
	stop     context.CancelFunc
	stateDir string
	log      string
	repo     string
}

func newCopilotFixture(t *testing.T, scenario ...string) *copilotFixture {
	t.Helper()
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
	copilottest.Install(t, executable)
	// Some tests create files in HOME (the user's Copilot configuration).
	t.Setenv("HOME", t.TempDir())
	copilottest.Set(t, copilottest.LogVariable, log)
	copilottest.Set(t, copilottest.ScenarioVariable, strings.Join(scenario, ","))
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
	f.stop = stop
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
	second := f.wait(t, followUp.RequestID)
	if second.Status != "completed" || !strings.Contains(second.Reply, "Answer: Explain more.") {
		t.Fatalf("follow-up = %s %q %s", second.Status, second.Reply, second.Error)
	}
	if cost := second.Cost; cost == nil || cost.Tokens == nil || cost.Tokens.InputTokens != 29200 {
		t.Errorf("cost of the follow-up = %+v, want its own tokens", second.Cost)
	}
	// Each of the two requests used 29700 tokens; the context holds 31000.
	if usage := second.Usage; usage == nil || usage.Total.TotalTokens != 59400 || usage.Latest == nil || usage.Latest.TotalTokens != 31000 || usage.ContextWindow != 200000 {
		t.Errorf("worker usage = %+v, want both requests and the context", second.Usage)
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

// The model list and the model check of a reviewer run Copilot in a
// throwaway home and checkout below the state directory, which go after use;
// a scratch directory with no ownership evidence survives the next start.
func TestCopilotThrowawaySessionsLiveBelowTheStateDirectoryAndGoAfterUse(t *testing.T) {
	f := &copilotFixture{stateDir: t.TempDir(), log: filepath.Join(t.TempDir(), "fake.log")}
	setFakeCopilot(t, f.log)
	f.repo = initStartupTestRepository(t)
	scratch := filepath.Join(f.stateDir, "copilot-scratch")
	leftover := filepath.Join(scratch, "home-of-a-crashed-service")
	// As the service leaves a home: its private files lie in a closed
	// directory.
	private := filepath.Join(leftover, "commands")
	if err := errors.Join(os.MkdirAll(filepath.Join(private, "tmp"), 0o700), os.Chmod(private, 0o500)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { copilottest.Unlock(leftover) })
	f.service = f.open(t)
	if info, err := os.Stat(private); err != nil || info.Mode().Perm() != 0o500 {
		t.Fatalf("the unregistered scratch directory was removed or altered: %v, %v", info, err)
	}

	report, err := f.service.ListModels(t.Context(), ModelCatalogInput{Runtime: RuntimeCopilot})
	if err != nil || len(report.Runtimes) != 1 || len(report.Runtimes[0].Models) == 0 {
		t.Fatalf("list_models = %+v, %v", report, err)
	}
	if _, err := f.service.PreviewWorkerStart(WorkerStartOptions{
		Repository: f.repo, Role: writing, Runtime: RuntimeCodex, Reviewer: ReviewerOptions{Runtime: RuntimeCopilot, Model: "gpt-6.2-sol"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(StartInput{
		Repository: f.repo, Role: writing, Runtime: RuntimeCodex, Task: "Edit.",
		Reviewer: ReviewerOptions{Runtime: RuntimeCopilot, Model: "gpt-9-imaginary"},
	}); err == nil {
		t.Fatal("a Copilot reviewer on an unknown model was accepted")
	}

	homes, directories := 0, 0
	for _, line := range readLines(t, f.log) {
		var entry struct {
			Args   []string `json:"args"`
			Home   string   `json:"home"`
			Method string   `json:"method"`
			Params struct {
				Cwd string `json:"cwd"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if len(entry.Args) != 0 && entry.Args[0] == "--acp" {
			homes++
			if !strings.HasPrefix(entry.Home, filepath.Join(mustEvalSymlinks(t, f.stateDir), copilotScratch)+string(filepath.Separator)) {
				t.Errorf("COPILOT_HOME %s is not below %s", entry.Home, scratch)
			}
		}
		if entry.Method == "session/new" {
			directories++
			if !strings.HasPrefix(entry.Params.Cwd, f.stateDir) && !strings.HasPrefix(entry.Params.Cwd, mustEvalSymlinks(t, f.stateDir)) {
				t.Errorf("the throwaway session's directory %s is not below the state directory %s", entry.Params.Cwd, f.stateDir)
			}
		}
	}
	if homes < 2 || directories < 2 {
		t.Fatalf("%d Copilot starts and %d sessions, want the model list and the model check", homes, directories)
	}
	if left, err := os.ReadDir(scratch); err != nil || len(left) != 1 || left[0].Name() != filepath.Base(leftover) {
		t.Fatalf("throwaway sessions left behind in %s: %v, %v", scratch, left, err)
	}
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func mustEvalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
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

func TestNextRequestRestoresTheSessionOfACanceledCopilotRequestWithoutExcerpts(t *testing.T) {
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
	if starts, loads := f.starts(t), f.loads(t); starts != 2 || loads != 1 {
		t.Fatalf("%d Copilot processes and %d loads, want the session in a second process", starts, loads)
	}
	if prompt := lastCopilotPrompt(t, f.log); strings.Contains(prompt, copilottest.WaitTask) || !strings.HasSuffix(prompt, "Continue.") {
		t.Errorf("the restored session got excerpts again:\n%s", prompt)
	}
}

// A stalled session may carry its fault into the follow-up: the cancel ends
// it, and the next request starts a fresh session with excerpts.
func TestCancelOfAStalledCopilotRequestStartsTheNextInAFreshSessionWithExcerpts(t *testing.T) {
	f := newCopilotFixture(t)
	f.service.SetStallLimit(100 * time.Millisecond)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.WaitTask)
	deadline := time.Now().Add(10 * time.Second)
	for status, _ := f.service.Status(receipt.RequestID); status.Stalled == nil; status, _ = f.service.Status(receipt.RequestID) {
		if time.Now().After(deadline) {
			t.Fatal("the request did not stall")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := f.service.Cancel(receipt.WorkerID, CancelOptions{}); err != nil {
		t.Fatal(err)
	}
	f.wait(t, receipt.RequestID)

	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Continue."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if status := f.wait(t, next.RequestID); status.Status != "completed" {
		t.Fatalf("next request = %s %q", status.Status, status.Error)
	}
	if starts := f.starts(t); starts != 2 {
		t.Fatalf("%d Copilot processes, want a fresh one after the stalled cancel", starts)
	}
	if prompt := lastCopilotPrompt(t, f.log); !strings.Contains(prompt, copilottest.WaitTask) || !strings.HasSuffix(prompt, "Continue.") {
		t.Errorf("the fresh session got no excerpts of the canceled request:\n%s", prompt)
	}
}

// fakeLogLines are the lines of the fake's log.
func fakeLogLines(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// indexOf is the first line at or after from that contains every part, or -1.
func indexOf(lines []string, from int, parts ...string) int {
	for index := max(from, 0); index < len(lines); index++ {
		matches := true
		for _, part := range parts {
			matches = matches && strings.Contains(lines[index], part)
		}
		if matches {
			return index
		}
	}
	return -1
}

// Interrupt & send on a Copilot worker: what Copilot still sends for the
// canceled turn lands in the canceled request, and the message goes out
// only after Copilot answered the canceled prompt.
func TestInterruptAndSendKeepsLateStepsInTheCanceledCopilotRequestAndWaitsForItsAnswer(t *testing.T) {
	f := newCopilotFixture(t, copilottest.SlowCancel)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.WaitTask)
	waitForReply(t, f.service, receipt.RequestID)

	next, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Do this instead.", Delivery: DeliveryInterrupt}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	stopped := f.wait(t, receipt.RequestID)
	followUp := f.wait(t, next.RequestID)
	if stopped.Status != canceled || followUp.Status != "completed" {
		t.Fatalf("requests = %s, %s %q", stopped.Status, followUp.Status, followUp.Error)
	}
	hasLateTool := func(status RequestStatus) bool {
		return slices.ContainsFunc(status.ToolGroups, func(group ToolGroup) bool { return group.ItemID == "late-tool" })
	}
	if !hasLateTool(stopped) || hasLateTool(followUp) {
		t.Fatalf("late step in canceled %v, in follow-up %v; want it only in the canceled request", hasLateTool(stopped), hasLateTool(followUp))
	}

	lines := fakeLogLines(t, f.log)
	answered := indexOf(lines, 0, `"stop_reason":"cancelled"`)
	prompt := indexOf(lines, 0, `"session/prompt"`, "Do this instead.")
	if answered < 0 || prompt < answered {
		t.Fatalf("the follow-up prompt (line %d) went out before the canceled prompt's answer (line %d)", prompt, answered)
	}
	if starts, loads := f.starts(t), f.loads(t); starts != 2 || loads != 1 {
		t.Fatalf("%d Copilot processes and %d loads, want the session in a second process", starts, loads)
	}
}

func TestCopilotSendNowJoinsTheRunningRequestWithOneReplyAndItsTokensOnce(t *testing.T) {
	f := newCopilotFixture(t)
	owner := WorkerOwner{OwnerID: "owner", OwnerLabel: "Copilot project"}
	receipt, err := f.service.Start(StartInput{Repository: f.repo, Runtime: RuntimeCopilot, Model: "gpt-6.2-sol", Task: copilottest.WaitTask, WorkerOwner: owner})
	if err != nil {
		t.Fatal(err)
	}
	waitForReply(t, f.service, receipt.RequestID)

	_, err = f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Not yours.", Delivery: DeliveryNow,
		WorkerOwner: WorkerOwner{OwnerID: "other", OwnerLabel: "Other"}}, Coordinator)
	if !errors.Is(err, ErrSendNowRefused) || !strings.Contains(err.Error(), "another conversation") {
		t.Fatalf("send now of another conversation = %v, want a refusal", err)
	}
	for _, text := range []string{"Also check the docs.", "And the tests. " + copilottest.FinishMessage} {
		sent, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: text, Delivery: DeliveryNow, WorkerOwner: owner}, Coordinator)
		if err != nil || sent.RequestID != receipt.RequestID || !sent.SentIntoRunningRequest {
			t.Fatalf("send now %q = %+v, %v", text, sent, err)
		}
	}

	status := f.wait(t, receipt.RequestID)
	if status.Status != "completed" || len(status.SentNow) != 2 || status.SentNow[0].Text != "Also check the docs." {
		t.Fatalf("request = %s %q, sent_now %+v", status.Status, status.Error, status.SentNow)
	}
	first, second := strings.Index(status.Reply, "Also: Also check the docs."), strings.Index(status.Reply, "Also: And the tests.")
	if !strings.Contains(status.Reply, "Waiting.") || first < 0 || second < first {
		t.Fatalf("reply = %q, want one reply that covers all three in order", status.Reply)
	}
	if status.Cost == nil || status.Cost.State != CostMeasured || status.Cost.Tokens == nil || status.Cost.Tokens.TotalTokens != 29700 {
		t.Fatalf("cost = %+v, want the tokens of the closing answer once", status.Cost)
	}
	if starts := f.starts(t); starts != 1 {
		t.Fatalf("%d Copilot processes", starts)
	}
}

// A message Copilot takes after the first prompt answered end_turn runs in
// the same request; the next queued request starts only after its answer.
func TestCopilotQueuedRequestStartsOnlyAfterTheAnswerToAMessageSentNow(t *testing.T) {
	f := newCopilotFixture(t, copilottest.TakeLate)
	receipt := f.start(t, "gpt-6.2-sol", copilottest.WaitTask)
	waitForReply(t, f.service, receipt.RequestID)

	if _, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Second question.", Delivery: DeliveryNow}, Coordinator); err != nil {
		t.Fatal(err)
	}
	queued, err := f.service.Submit(SubmitInput{WorkerID: receipt.WorkerID, Task: "Third question."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	first := f.wait(t, receipt.RequestID)
	next := f.wait(t, queued.RequestID)
	if first.Status != "completed" || !strings.HasSuffix(first.Reply, "Answer: Second question.") {
		t.Fatalf("first request = %s %q", first.Status, first.Reply)
	}
	if next.Status != "completed" || strings.Contains(next.Reply, "Second question") || strings.Contains(next.Reply, "First turn done") {
		t.Fatalf("queued request = %s %q, want none of the first request's events", next.Status, next.Reply)
	}

	lines := fakeLogLines(t, f.log)
	firstAnswer := indexOf(lines, 0, `"answered"`)
	secondAnswer := indexOf(lines, firstAnswer+1, `"answered"`)
	prompt := indexOf(lines, 0, `"session/prompt"`, "Third question.")
	if firstAnswer < 0 || secondAnswer < 0 || prompt < secondAnswer {
		t.Fatalf("the queued prompt (line %d) went out before the answer to the message sent now (line %d)", prompt, secondAnswer)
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

// Without a registered Copilot backend, a Copilot worker's records load, its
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

	t.Run("without the runtime", func(t *testing.T) {
		replaceBackends(t, f.stateDir, func(s *Service, previous func(*Service) *worker.Registry) *worker.Registry {
			backends := previous(s)
			backends.Register(worker.Runtime(RuntimeCopilot), nil)
			return backends
		})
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
			if err == nil || !strings.Contains(err.Error(), `unsupported worker runtime "copilot"`) {
				t.Fatalf("next request = %v, want it to name the unknown runtime", err)
			}
			if err := service.CloseWorker(t.Context(), workerID); err != nil {
				t.Fatal(err)
			}
		})
	})
	if starts := f.starts(t); starts != startsBefore {
		t.Fatalf("a build without the runtime ran Copilot %d times", starts-startsBefore)
	}
	if _, err := os.Stat(f.home(workerID)); err != nil {
		t.Fatalf("the home went without the runtime: %v", err)
	}

	t.Run("with the runtime again", func(t *testing.T) {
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
