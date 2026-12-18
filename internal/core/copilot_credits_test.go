package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotReportsSeparateCreditsForTwoPrompts(t *testing.T) {
	f := newCopilotFixture(t)
	first := f.start(t, "", "First question.")
	requireCreditSummary(t, f.wait(t, first.RequestID), "15.68 credits (measured)")

	next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Second question."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	requireCreditSummary(t, f.wait(t, next.RequestID), "0.43 credits (measured)")
	requireCreditSummary(t, f.wait(t, first.RequestID), "15.68 credits (measured)")
}

func TestCopilotCreditSummariesReachWorkerListRunSumAndBriefEntry(t *testing.T) {
	f := newCopilotFixture(t)
	first, err := f.service.Start(StartInput{Repository: f.repo, Runtime: RuntimeCopilot, RunLabel: "credits", Task: "First question."})
	if err != nil {
		t.Fatal(err)
	}
	status := f.wait(t, first.RequestID)
	if entry := compactEntry(status); !strings.Contains(entry.Cost, "15.68 credits (measured)") ||
		!strings.Contains(entry.briefLine(), "15.68 credits (measured)") {
		t.Errorf("brief cost = %q in %q", entry.Cost, entry.briefLine())
	}
	next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Second question."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	f.wait(t, next.RequestID)
	list := f.service.ListWorkers("", true)
	if len(list.Workers) != 1 || list.Workers[0].LatestRequestCost == nil || !strings.Contains(list.Workers[0].LatestRequestCost.Summary, "0.43 credits (measured)") {
		t.Errorf("worker list = %+v, want the second request's measured credits", list)
	}
	if sum := f.service.Snapshot().RunCostLine("credits"); !strings.Contains(sum, "copilot 16.11 credits (measured)") || strings.Contains(sum, "$") {
		t.Errorf("run sum = %q, want the sum in credits alongside tokens", sum)
	}
}

func TestCopilotCreditsOfSendNowCountOnce(t *testing.T) {
	for _, scenario := range []string{"default", copilottest.EndTurnFirst} {
		t.Run(scenario, func(t *testing.T) {
			f := newCopilotFixture(t, scenario)
			first := f.start(t, "", copilottest.WaitTask)
			waitForReply(t, f.service, first.RequestID)
			_, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: copilottest.FinishMessage, Delivery: DeliveryNow}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			requireCreditSummary(t, f.wait(t, first.RequestID), "15.68 credits (measured)")
		})
	}
}

func TestCopilotReportsCheckpointStates(t *testing.T) {
	for _, test := range []struct{ scenario, want string }{
		{"missing status", "15.68 credits (measured)"},
		{copilottest.CreditsPartial, "15.68 credits (partial)"},
		{copilottest.CreditsUnavailable, "credits (unavailable)"},
	} {
		t.Run(test.scenario, func(t *testing.T) {
			f := newCopilotFixture(t, test.scenario)
			first := f.start(t, "", "First question.")
			requireCreditSummary(t, f.wait(t, first.RequestID), test.want)
		})
	}
}

func TestCopilotCreditsArrivingAfterAnAnswerBelongToThatRequest(t *testing.T) {
	f := newCopilotFixture(t, copilottest.CreditsAfterAnswer)
	first := f.start(t, "", "First question.")
	f.wait(t, first.RequestID)
	next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: copilottest.WaitTask}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	waitForReply(t, f.service, next.RequestID)
	status, err := f.service.Status(first.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	requireCreditSummary(t, status, "15.68 credits (measured)")
}

func TestCopilotMissingCheckpointsCannotChargeTheNextRequest(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		f := newCopilotFixture(t)
		f.service.SetStallLimit(0)
		first := f.start(t, "", copilottest.WaitTask)
		waitForReply(t, f.service, first.RequestID)
		if _, err := f.service.Cancel(first.WorkerID, CancelOptions{}); err != nil {
			t.Fatal(err)
		}
		requireCreditSummary(t, f.wait(t, first.RequestID), "credits (partial)")
		next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Second question."}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		requireCreditSummary(t, f.wait(t, next.RequestID), "credits (partial)")
	})
	t.Run("process exit", func(t *testing.T) {
		f := newCopilotFixture(t)
		first := f.start(t, "", copilottest.ExitTask)
		requireCreditSummary(t, f.wait(t, first.RequestID), "credits (partial)")
		next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Second question."}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		requireCreditSummary(t, f.wait(t, next.RequestID), "15.68 credits (measured)")
	})
}

func TestCopilotCreditsAfterLoadingIgnoreReplaysAndUseTheRightBaseline(t *testing.T) {
	for _, test := range []struct{ scenario, want string }{
		{copilottest.CreditsReplayOnLoad, "0.43 credits (measured)"},
		{copilottest.CreditsReplayOnLoad + "," + copilottest.CreditsResetOnLoad, "0.333 credits (measured)"},
	} {
		t.Run(test.scenario, func(t *testing.T) {
			f := newCopilotFixture(t, test.scenario)
			first := f.start(t, "", "First question.")
			requireCreditSummary(t, f.wait(t, first.RequestID), "15.68 credits (measured)")
			reopenCreditsService(t, f)
			next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Second question."}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			requireCreditSummary(t, f.wait(t, next.RequestID), test.want)
			requireCreditSummary(t, f.wait(t, first.RequestID), "15.68 credits (measured)")
			if lines := fakeLogLines(t, f.log); indexOf(lines, 0, `"session/load"`) < 0 {
				t.Fatal("the service did not load the saved session")
			}
		})
	}
}

func TestCopilotLoadsHistoryFromBeforeCreditMeasurements(t *testing.T) {
	f := newCopilotFixture(t, copilottest.CreditsReplayOnLoad)
	first := f.start(t, "", "First question.")
	initial := f.wait(t, first.RequestID)
	if initial.Status != "completed" || initial.Cost == nil || initial.Cost.Tokens == nil {
		t.Fatalf("first request = %s (%s), cost %+v", initial.Status, initial.Error, initial.Cost)
	}
	f.stop()
	f.service.WaitForShutdown()

	// Keep the pre-credit fields written by the previous version, including
	// the native session ID and token cost.
	for _, name := range []string{first.RequestID + ".json", workerFilename(first.WorkerID)} {
		path := filepath.Join(f.stateDir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]any
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		delete(record, "copilot_session_credits")
		if request, ok := record["request"].(map[string]any); ok {
			delete(request["cost"].(map[string]any), "credits")
		}
		data, err = json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.service = f.open(t)
	if got := f.wait(t, first.RequestID); got.Cost == nil || got.Cost.Tokens == nil || *got.Cost.Tokens != *initial.Cost.Tokens ||
		strings.Contains(got.Cost.Summary, "credits") {
		t.Fatalf("restored old cost = %+v, want the earlier tokens", got.Cost)
	}
	next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Second question."}, Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	requireCreditSummary(t, f.wait(t, next.RequestID), "credits (partial)")
}

func reopenCreditsService(t *testing.T, f *copilotFixture) {
	t.Helper()
	f.stop()
	f.service.WaitForShutdown()
	f.service = f.open(t)
}

func TestCopilotCreditCapStartAndProfile(t *testing.T) {
	for _, name := range []string{"direct", "profile", "below minimum", "other runtime"} {
		t.Run(name, func(t *testing.T) {
			f := newCopilotFixture(t)
			input := map[string]any{"runtime": "copilot", "repository": f.repo, "task": "First question.", "max_credits": 30}
			switch name {
			case "profile":
				var profile WorkerProfileInput
				if err := json.Unmarshal([]byte(`{"name":"limited","runtime":"copilot","max_credits":30}`), &profile); err != nil {
					t.Fatal(err)
				}
				if _, err := f.service.SaveWorkerProfile(profile); err != nil {
					t.Fatal(err)
				}
				delete(input, "max_credits")
				input["profile"] = "limited"
			case "below minimum":
				input["max_credits"] = 5
			case "other runtime":
				input["runtime"] = "codex"
			}
			data, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var start StartInput
			if err := json.Unmarshal(data, &start); err != nil {
				t.Fatal(err)
			}
			receipt, err := f.service.Start(start)
			switch name {
			case "below minimum":
				if err == nil || !strings.Contains(err.Error(), "minimum is 30") {
					t.Fatalf("start with 5 credits = %v, want refusal naming the minimum", err)
				}
			case "other runtime":
				if err == nil || !strings.Contains(err.Error(), "max_credits applies only to Copilot CLI") {
					t.Fatalf("Codex start with max_credits = %v, want refusal naming the runtime", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				requireCreditSummary(t, f.wait(t, receipt.RequestID), "15.68 credits (measured)")
				lines := fakeLogLines(t, f.log)
				if indexOf(lines, 0, `"args"`, `"--max-ai-credits=30"`) < 0 {
					t.Fatal("the fake process got no --max-ai-credits=30")
				}
			}
		})
	}
}

func TestCopilotExhaustedSessionRefusesLaterPromptsAcrossServiceRestart(t *testing.T) {
	for _, scenario := range []string{"default", copilottest.CreditErrorAfterCheckpoint, copilottest.ExitAfterCreditCap} {
		t.Run(scenario, func(t *testing.T) {
			checkCapRefusal(t, scenario)
		})
	}
}

func checkCapRefusal(t *testing.T, scenario string) {
	t.Helper()
	f := newCopilotFixture(t, scenario)
	var input StartInput
	if err := json.Unmarshal([]byte(`{"runtime":"copilot","max_credits":30}`), &input); err != nil {
		t.Fatal(err)
	}
	input.Repository, input.Task = f.repo, copilottest.ExhaustCreditsTask
	first, err := f.service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	hit := f.wait(t, first.RequestID)
	const used = "30.04/30"
	data, _ := json.Marshal(hit)
	if hit.Status != "failed" || !strings.Contains(hit.Error, "Session limit reached ("+used+" AI credits used)") ||
		!strings.Contains(string(data), `"summary":"30.04/30 credits used`) {
		t.Fatalf("cap hit = %s, error %q, status %s", hit.Status, hit.Error, data)
	}
	requireCreditSummary(t, hit, "30.04 credits (measured)")

	starts := f.starts(t)
	before := fakeLogLines(t, f.log)
	for _, afterRestart := range []bool{false, true} {
		if afterRestart {
			reopenCreditsService(t, f)
		}
		next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Must not be sent."}, Coordinator)
		if err != nil {
			t.Fatal(err)
		}
		status := f.wait(t, next.RequestID)
		if status.Status != "failed" || !strings.Contains(status.Error, used+" AI credits used") ||
			!strings.Contains(status.Error, "restart with a higher cap") {
			t.Fatalf("afterRestart=%v: %s (%s)", afterRestart, status.Status, status.Error)
		}
		lines := fakeLogLines(t, f.log)
		if indexOf(lines, len(before), `"session/prompt"`) >= 0 {
			t.Fatal("sent a prompt to the exhausted session")
		}
		if f.starts(t) != starts || indexOf(lines, len(before), `"session/load"`) >= 0 {
			t.Fatal("the exhausted worker opened or loaded a session")
		}
		workers := f.service.List().Workers
		if len(workers) != 1 || workers[0].ID != first.WorkerID || workers[0].StartupFailed || workers[0].NativeSessionID == "" {
			t.Fatalf("the existing worker did not keep its session: %+v", workers)
		}
	}
	if _, err := f.service.RestartWithModel(t.Context(), first.WorkerID, codex.ModelSettings{Model: "gpt-6.2-sol"}); err == nil ||
		!strings.Contains(err.Error(), used+" AI credits used") || f.starts(t) != starts {
		t.Fatalf("same-worker model retry began opening Copilot: %v", err)
	}
}

func TestCopilotLateCapErrorLeavesCompletedRequestAndBlocksNextPrompt(t *testing.T) {
	f := newCopilotFixture(t, copilottest.CreditErrorAfterAnswer)
	first, err := f.service.Start(StartInput{Runtime: RuntimeCopilot, MaxCredits: profilePointer(30), Repository: f.repo, Task: copilottest.ExhaustCreditsTask})
	if err != nil {
		t.Fatal(err)
	}
	if result := f.wait(t, first.RequestID); result.Status != completed {
		t.Fatalf("first request = %s (%s)", result.Status, result.Error)
	}
	waitForCopilotCreditStatus(t, f, first.RequestID, func(status RequestStatus) bool {
		return status.CreditCap != nil && status.CreditCap.Exhausted
	})
	reopenCreditsService(t, f)
	if result := f.wait(t, first.RequestID); result.Status != completed {
		t.Fatalf("late cap error changed the finished request: %s (%s)", result.Status, result.Error)
	}
	follow := submitAndWait(t, f.service, first.WorkerID, "Must not be sent.")
	if follow.Status != failed || !strings.Contains(follow.Error, "30.04/30 AI credits used") {
		t.Fatalf("late cap was not saved: %s (%s)", follow.Status, follow.Error)
	}
}

func TestCopilotCapNoticeWithoutAModelCallFailsTheRequest(t *testing.T) {
	f := newCopilotFixture(t)
	first, err := f.service.Start(StartInput{Runtime: RuntimeCopilot, MaxCredits: profilePointer(30), Repository: f.repo, Task: copilottest.CreditCapNoticeTask})
	if err != nil {
		t.Fatal(err)
	}
	if result := f.wait(t, first.RequestID); result.Status != failed || !strings.Contains(result.Error, "Session limit reached") ||
		result.CreditCap == nil || !result.CreditCap.Exhausted {
		t.Fatalf("cap notice = %s (%s), cap %+v", result.Status, result.Error, result.CreditCap)
	}
	next := submitAndWait(t, f.service, first.WorkerID, "Must not be sent.")
	if next.Status != failed || !strings.Contains(next.Error, "AI credits used unknown (cap 30)") {
		t.Fatalf("follow-up after a cap notice without a checkpoint = %s (%s)", next.Status, next.Error)
	}
}

// Copilot's limit notice follows the model's report as a message of its own.
// The request fails because the limit ended it, keeps the report as its reply,
// and the worker takes no further request.
func TestCopilotLimitNoticeAfterTheReportFailsTheRequestAndKeepsTheReport(t *testing.T) {
	f := newCopilotFixture(t)
	first, err := f.service.Start(StartInput{Runtime: RuntimeCopilot, MaxCredits: profilePointer(30), Repository: f.repo, Task: copilottest.CreditLimitAfterReportTask})
	if err != nil {
		t.Fatal(err)
	}
	result := f.wait(t, first.RequestID)
	if result.Status != failed || !strings.Contains(result.Error, "credit limit ended the request") ||
		result.CreditCap == nil || !result.CreditCap.Exhausted {
		t.Fatalf("limit notice = %s (%s), cap %+v", result.Status, result.Error, result.CreditCap)
	}
	if !strings.Contains(result.Reply, copilottest.CreditLimitReport) {
		t.Errorf("reply = %q, want the model's report in it", result.Reply)
	}
	next := submitAndWait(t, f.service, first.WorkerID, "Must not be sent.")
	if next.Status != failed || !strings.Contains(next.Error, "higher cap") {
		t.Fatalf("follow-up after the limit = %s (%s), want it refused", next.Status, next.Error)
	}
}

func TestCopilotUnstoredCapStillBlocksTheWorkerInMemory(t *testing.T) {
	f := newCopilotFixture(t, copilottest.ExitAfterCreditCap)
	f.service.backends.Register(worker.Runtime(RuntimeCopilot), observedCopilotBackend{
		Backend: f.service.copilotBackend(),
		dispatched: func(_ worker.Session, req *worker.Request) {
			original := req.RecordCopilotCredits
			req.RecordCopilotCredits = func(id string, state worker.SessionCredits, usage worker.RequestUsage) error {
				if state.Exhausted != "" {
					f.service.mu.Lock()
					if f.service.setAside == nil {
						f.service.setAside = make(map[string]bool)
					}
					f.service.setAside[req.WorkerID] = true
					f.service.mu.Unlock()
					defer func() {
						f.service.mu.Lock()
						delete(f.service.setAside, req.WorkerID)
						f.service.mu.Unlock()
					}()
				}
				return original(id, state, usage)
			}
		},
	})
	first, err := f.service.Start(StartInput{Runtime: RuntimeCopilot, MaxCredits: profilePointer(30), Repository: f.repo, Task: copilottest.ExhaustCreditsTask})
	if err != nil {
		t.Fatal(err)
	}
	if result := f.wait(t, first.RequestID); result.Status != failed || !strings.Contains(result.Error, "record Copilot CLI credits") {
		t.Fatalf("unsaved cap = %s (%s)", result.Status, result.Error)
	}
	starts := f.starts(t)
	if _, err := f.service.RestartWithModel(t.Context(), first.WorkerID, codex.ModelSettings{Model: "gpt-6.2-sol"}); err == nil ||
		!strings.Contains(err.Error(), "30.04/30 AI credits used") || f.starts(t) != starts {
		t.Fatalf("same-worker retry tried to reopen Copilot despite its unsaved cap: %v", err)
	}
	next := submitAndWait(t, f.service, first.WorkerID, "Must not be sent.")
	if next.Status != failed || !strings.Contains(next.Error, "30.04/30 AI credits used") || f.starts(t) != starts {
		t.Fatalf("follow-up after unsaved cap = %s (%s); Copilot starts = %d, want %d", next.Status, next.Error, f.starts(t), starts)
	}
}

func TestCopilotCheckpointsDuringCallsLeaveTheNextBaselineUnknown(t *testing.T) {
	for _, task := range []string{copilottest.DuplicateDuringCallTask, copilottest.LateDuringCallTask, copilottest.CheckpointDuringSubagentTask} {
		t.Run(task, func(t *testing.T) {
			f := newCopilotFixture(t, copilottest.CreditsReplayOnLoad)
			first := f.start(t, "", "First question.")
			requireCreditSummary(t, f.wait(t, first.RequestID), "15.68 credits (measured)")
			next, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: task}, Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			var interrupted RequestStatus
			if task == copilottest.CheckpointDuringSubagentTask {
				interrupted = f.wait(t, next.RequestID)
				reopenCreditsService(t, f)
			} else {
				waitForReply(t, f.service, next.RequestID)
				if _, err := f.service.Cancel(first.WorkerID, CancelOptions{}); err != nil {
					t.Fatal(err)
				}
				interrupted = f.wait(t, next.RequestID)
			}
			if task != copilottest.LateDuringCallTask {
				requireCreditSummary(t, interrupted, "credits (partial)")
			}
			result := submitAndWait(t, f.service, first.WorkerID, "Continue.")
			if c := result.Cost.Credits; c == nil || c.State != worker.CreditsPartial || c.NanoAIU != nil {
				t.Fatalf("next request credits = %+v, want unknown partial amount", c)
			}
		})
	}
}

func TestCopilotFurtherCallPersistsPartialUntilTheNextCheckpoint(t *testing.T) {
	f := newCopilotFixture(t, copilottest.TakeLate)
	first := f.start(t, "", copilottest.WaitTask)
	waitForReply(t, f.service, first.RequestID)
	if _, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Delivery: DeliveryNow, Task: copilottest.CreditFollowUpWaitTask}, Coordinator); err != nil {
		t.Fatal(err)
	}
	status := waitForCopilotCreditStatus(t, f, first.RequestID, func(status RequestStatus) bool {
		return strings.Contains(status.Reply, "Waiting on the next call.")
	})
	requireCreditSummary(t, status, "15.68 credits (partial)")
	data, err := os.ReadFile(filepath.Join(f.stateDir, first.RequestID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted requestRecord
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Request.Cost.Credits.State != worker.CreditsPartial {
		t.Fatalf("persisted credits = %+v", persisted.Request.Cost.Credits)
	}
	if _, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Delivery: DeliveryNow, Task: "Conclude."}, Coordinator); err != nil {
		t.Fatal(err)
	}
	requireCreditSummary(t, f.wait(t, first.RequestID), "16.54 credits (measured)")
}

func TestCopilotFreshCappedSessionShowsZeroBeforeItsFirstCall(t *testing.T) {
	f := newCopilotFixture(t)
	first, err := f.service.Start(StartInput{Runtime: RuntimeCopilot, MaxCredits: profilePointer(30), Repository: f.repo, Task: copilottest.CreditWaitBeforeModelTask})
	if err != nil {
		t.Fatal(err)
	}
	waitForReply(t, f.service, first.RequestID)
	status, err := f.service.Status(first.RequestID)
	if err != nil || status.CreditCap == nil || status.CreditCap.Summary != "0/30 credits used" {
		t.Fatalf("fresh cap = %+v (%v)", status.CreditCap, err)
	}
}

func waitForCopilotCreditStatus(t *testing.T, f *copilotFixture, id string, ready func(RequestStatus) bool) RequestStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := f.service.Status(id)
		if err != nil {
			t.Fatal(err)
		}
		if ready(status) {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("request %s (%s), reply %q, cap %+v", status.Status, status.Error, status.Reply, status.CreditCap)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCostSumWithOnlyCreditsReportsMissingTokens(t *testing.T) {
	t.Parallel()
	nano := int64(430_000_000)
	part := costPart{record: &CostRecord{Runtime: RuntimeCopilot, Credits: &worker.Credits{
		NanoAIU: &nano, State: worker.CreditsExact, Measured: true,
	}}}
	sum := sumCosts([]costPart{part})
	if !sum.Incomplete || sum.Partial != 1 || sum.NotReported != 0 || !strings.Contains(sum.summary(), "0.43 credits (measured)") {
		t.Fatalf("credit-only sum = %+v (%s)", sum, sum.summary())
	}
}

func TestCopilotProfileCapIsInheritedOnlyByCopilot(t *testing.T) {
	f := newCopilotFixture(t)
	if _, err := f.service.SaveWorkerProfile(WorkerProfileInput{Name: "capped", Runtime: profilePointer(RuntimeCopilot), MaxCredits: profilePointer(30)}); err != nil {
		t.Fatal(err)
	}
	launch, err := f.service.resolveStart(askedStart{Profile: "capped", Runtime: RuntimeCodex}, nil)
	if err != nil || launch.MaxCredits != nil {
		t.Fatalf("profile with overridden runtime = %+v (%v)", launch, err)
	}
	if _, err := f.service.resolveStart(askedStart{Profile: "capped", Runtime: RuntimeCodex, MaxCredits: profilePointer(30)}, nil); err == nil {
		t.Fatal("Codex took an explicit cap")
	}
}

// The restart path can read these identities after it releases the service
// lock. Taking a checkpoint must not write them even when their values agree.
func TestCopilotCreditCheckpointDoesNotRewriteImmutableIdentities(t *testing.T) {
	t.Parallel()
	s := &Service{requestState: newRequestState(t.TempDir())}
	run := &workerRun{worker: Worker{ID: "worker", Runtime: RuntimeCopilot, NativeSessionID: "session"}}
	req := &requestRun{request: Request{Receipt: Receipt{RequestID: "request_fixture", WorkerID: "worker"}}}
	read := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-read
		if run.worker.ID != "worker" || req.request.RequestID != "request_fixture" {
			t.Error("credit checkpoint changed an immutable identity")
		}
	}()
	s.afterHistoryWrite = func() {
		s.afterHistoryWrite = nil
		close(read)
	}
	credits := &worker.Credits{State: worker.CreditsPartial}
	if err := s.recordCopilotCredits(run, req, "session", worker.SessionCredits{Gap: true}, worker.RequestUsage{Credits: credits}); err != nil {
		t.Fatal(err)
	}
	<-done
}

func TestCopilotOpenModelCallAgesAndCanStall(t *testing.T) {
	f := newCopilotFixture(t)
	f.service.SetStallLimit(100 * time.Millisecond)
	first := f.start(t, "", copilottest.WaitTask)
	waitForReply(t, f.service, first.RequestID)
	deadline := time.Now().Add(4 * time.Second)
	for {
		status, err := f.service.Status(first.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		call := modelCallFromStatus(t, status)
		if status.Stalled != nil && call.Age >= 1 && strings.HasPrefix(call.Summary, "model call open for ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("model call = %+v, stalled = %+v", call, status.Stalled)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCopilotModelCallClosesOnCancelAndProcessExit(t *testing.T) {
	for _, action := range []string{"cancel", "exit"} {
		t.Run(action, func(t *testing.T) {
			f := newCopilotFixture(t, copilottest.ExitAfterMessage)
			first := f.start(t, "", copilottest.WaitTask)
			waitForReply(t, f.service, first.RequestID)
			status, err := f.service.Status(first.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			if call := modelCallFromStatus(t, status); call.Summary == "" {
				t.Fatal("no model call open before stopping the request")
			}
			want := "canceled"
			if action == "cancel" {
				if _, err := f.service.Cancel(first.WorkerID, CancelOptions{}); err != nil {
					t.Fatal(err)
				}
			} else {
				want = "failed"
				_, err := f.service.Submit(SubmitInput{WorkerID: first.WorkerID, Task: "Exit now.", Delivery: DeliveryNow}, Coordinator)
				if err != nil {
					t.Fatal(err)
				}
			}
			status = f.wait(t, first.RequestID)
			if call := modelCallFromStatus(t, status); status.Status != want || call.Summary != "" {
				t.Fatalf("request = %s (%s), model call %+v", status.Status, status.Error, call)
			}
		})
	}
}

type modelCallView struct {
	Age     int    `json:"age_seconds"`
	Summary string `json:"summary"`
}

func modelCallFromStatus(t *testing.T, status RequestStatus) modelCallView {
	t.Helper()
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Call modelCallView `json:"model_call"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result.Call
}

func requireCreditSummary(t *testing.T, status RequestStatus, want string) {
	t.Helper()
	if status.Cost == nil || (status.Cost.Summary != want && !strings.HasSuffix(status.Cost.Summary, " · "+want)) ||
		status.Cost.RuntimeCostUSD != nil || status.Cost.APIPriceEquivalentUSD != nil {
		t.Fatalf("request %s (%s) cost = %+v, want %q alongside tokens", status.Status, status.Error, status.Cost, want)
	}
}
