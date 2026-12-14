package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

func TestCopilotReportsSeparateCreditsForTwoPrompts(t *testing.T) {
	f := newCopilotCreditsFixture(t)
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
	f := newCopilotCreditsFixture(t)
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
			f := newCopilotCreditsFixture(t, scenario)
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
			f := newCopilotCreditsFixture(t, test.scenario)
			first := f.start(t, "", "First question.")
			requireCreditSummary(t, f.wait(t, first.RequestID), test.want)
		})
	}
}

func TestCopilotCreditsArrivingAfterAnAnswerBelongToThatRequest(t *testing.T) {
	f := newCopilotCreditsFixture(t, copilottest.CreditsAfterAnswer)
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
		f := newCopilotCreditsFixture(t)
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
		f := newCopilotCreditsFixture(t)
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
			f := newCopilotCreditsFixture(t, test.scenario)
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
	f := newCopilotCreditsFixture(t, copilottest.CreditsReplayOnLoad)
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
			f := newCopilotCreditsFixture(t)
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
	f := newCopilotCreditsFixture(t)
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
		if afterRestart && (indexOf(lines, len(before), `"session/load"`) < 0 ||
			indexOf(lines, len(before), `"args"`, `"--max-ai-credits=30"`) < 0) {
			t.Fatal("the capped session was not loaded with the same soft cap")
		}
	}
}

func TestCopilotOpenModelCallAgesAndCanStall(t *testing.T) {
	f := newCopilotCreditsFixture(t)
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
			f := newCopilotCreditsFixture(t, copilottest.ExitAfterMessage)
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

func newCopilotCreditsFixture(t *testing.T, scenarios ...string) *copilotFixture {
	t.Helper()
	copilot.SetTemporaryParentForTest(t)
	return newCopilotFixture(t, scenarios...)
}
