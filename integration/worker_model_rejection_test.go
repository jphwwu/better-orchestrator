package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkerCanReplaceAnObsoleteModelAfterRestart(t *testing.T) {
	for _, viaPicker := range []bool{false, true} {
		name := "request"
		if viaPicker {
			name = "picker"
		}
		t.Run(name, func(t *testing.T) {
			obsolete := filepath.Join(t.TempDir(), "model-obsolete")
			t.Setenv("BETTER_ORCHESTRATOR_TEST_OBSOLETE_MODEL", obsolete)
			h := newSessionFixture(t)
			worker := startModelFixtureWorker(h)
			if err := h.service.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			if err := h.service.Wait(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(obsolete, nil, 0600); err != nil {
				t.Fatal(err)
			}
			h.startService()

			args := []string{"submit", "--worker", worker.WorkerID, "--task", reportModelTask}
			if viaPicker {
				terminal := openTerminalAt(h, 20, 50)
				terminal.expectConversation(h.context, t, h.repo)
				terminal.typeKeys(t, "\x1b[19~")
				terminal.expect(h.context, t, "Next other-fixture-model · low")
				terminal.typeKeys(t, "\r")
				terminal.expect(h.context, t, "Model change queued")
			} else {
				args = append(args, "--model", otherFixtureModel)
			}
			changed := cliJSON[testReceipt](h, args...)
			expectWorkerTurnSettings(h, changed, "other-fixture-model/low")

			next := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", reportModelTask)
			expectWorkerTurnSettings(h, next, "other-fixture-model/low")
		})
	}
}

const (
	otherFixtureModel      = "other-fixture-model"
	reportModelTask        = "Report the effective model settings."
	mismatchedModelTask    = "Apply model settings incorrectly."
	invalidModelParamsTask = "Reject the selected model with invalid parameters."
	disconnectedModelTask  = "Disconnect while applying the selected model."
	unconfirmedModelTask   = "Apply a model without confirming it."
)

func TestCancelUnconfirmedModelChangeRestoresVerifiedSettings(t *testing.T) {
	h := newSessionFixture(t)
	// Only the owning conversation may cancel the worker.
	h = inClaudeConversation(h, deliveryOwnerSession)
	worker := startModelFixtureWorker(h)
	change := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", unconfirmedModelTask,
		"--model", otherFixtureModel)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", change.RequestID).Reply == partialReply
	})

	cliJSON[cancelReceipt](h, "cancel", worker.WorkerID)
	if result := cliJSON[testRequest](h, "wait", change.RequestID); result.Status != "canceled" || result.Error != "" {
		t.Fatalf("canceled model change = %+v", result)
	}
	next := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", reportModelTask)
	expectWorkerTurnSettings(h, next, "fixture-model/low")
}

func TestRejectedWorkerModelChoiceDoesNotBlockLaterTurns(t *testing.T) {
	cases := []struct {
		name        string
		task        string
		wantError   string
		modelAbsent bool
		restart     bool
	}{
		{name: "settings mismatch", task: mismatchedModelTask, wantError: "Codex applied model", restart: true},
		{name: "removed from catalog", task: reportModelTask, wantError: "unsupported Codex model", modelAbsent: true},
		{name: "invalid parameters", task: invalidModelParamsTask, wantError: "selected model is no longer available"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if test.modelAbsent {
				t.Setenv("BETTER_ORCHESTRATOR_TEST_MISSING_MODEL", "1")
			}

			h := newSessionFixture(t)
			worker := startModelFixtureWorker(h)
			queueOtherFixtureModel(h)

			rejected := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", test.task)
			result := cliJSON[testRequest](h, "wait", rejected.RequestID)
			if result.Status != "failed" || !strings.Contains(result.Error, test.wantError) {
				t.Fatalf("rejected choice = %+v", result)
			}

			next := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", reportModelTask)
			expectWorkerTurnSettings(h, next, "fixture-model/low")

			if test.restart {
				if err := h.service.Process.Signal(os.Interrupt); err != nil {
					t.Fatal(err)
				}
				if err := h.service.Wait(); err != nil {
					t.Fatal(err)
				}
				h.startService()

				restored := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", reportModelTask)
				expectWorkerTurnSettings(h, restored, "fixture-model/low")
			}
		})
	}
}

func TestRetryableWorkerModelChoiceIsRetained(t *testing.T) {
	cases := []struct {
		name      string
		task      string
		wantError string
		flags     []string
	}{
		{name: "App Server disconnect", task: disconnectedModelTask, wantError: "disconnected"},
		{name: "invalid explicit choice", task: reportModelTask, wantError: "unsupported Codex model",
			flags: []string{"--model", "unsupported-fixture-model"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			h := newSessionFixture(t)
			worker := startModelFixtureWorker(h)
			queueOtherFixtureModel(h)

			args := []string{"submit", "--worker", worker.WorkerID, "--task", test.task}
			failed := cliJSON[testReceipt](h, append(args, test.flags...)...)
			result := cliJSON[testRequest](h, "wait", failed.RequestID)
			if result.Status != "failed" || !strings.Contains(result.Error, test.wantError) {
				t.Fatalf("failed request = %+v", result)
			}

			next := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", reportModelTask)
			expectWorkerTurnSettings(h, next, "other-fixture-model/low")
		})
	}
}

func startModelFixtureWorker(h *harness) testReceipt {
	h.t.Helper()
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", reportModelTask,
		"--model", "fixture-model", "--effort", "low")
	expectWorkerTurnSettings(h, worker, "fixture-model/low")
	return worker
}

func queueOtherFixtureModel(h *harness) {
	h.t.Helper()

	terminal := openTerminalAt(h, 20, 50)
	terminal.expectConversation(h.context, h.t, h.repo)
	terminal.typeKeys(h.t, "\x1b[19~")
	terminal.expect(h.context, h.t, "Next fixture-model · low")
	terminal.typeKeys(h.t, "\x1b[B")
	terminal.expect(h.context, h.t, "Next other-fixture-model · low")
	terminal.typeKeys(h.t, "\r")
	terminal.expect(h.context, h.t, "Model change queued")
}
