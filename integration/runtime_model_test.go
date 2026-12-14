package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestFollowUpChangesWorkerModelInTheSameConversation(t *testing.T) {
	traceDir := traceAppServerInput(t)
	h := newHarness(t, http.HandlerFunc(replyWithModelSettings))
	session := connectMCP(h)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Start the conversation.",
		"--model", "gpt-6.2-sol", "--effort", "low")
	expectWorkerTurnSettings(h, worker, "gpt-6.2-sol/low")

	input := map[string]any{
		"worker_id": worker.WorkerID, "task": "Change settings.", "model": "gpt-6.2-astra",
		"effort": "high", "submission_id": "change-model",
	}
	changed := mcpJSON[testReceipt](h, session, "submit_request", input)
	expectWorkerTurnSettings(h, changed, "gpt-6.2-astra/high")

	if retry := mcpJSON[testReceipt](h, session, "submit_request", input); retry != changed {
		t.Fatalf("retry returned %+v, want %+v", retry, changed)
	}

	conflicting := maps.Clone(input)
	conflicting["effort"] = "ultra"
	expectMCPRequestError(h, session, "submit_request", conflicting, "submission ID is already associated with a different submission")

	followUp := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Continue with the new settings.")
	expectWorkerTurnSettings(h, followUp, "gpt-6.2-astra/high")
	assertThreadStarts(t, traceDir, map[modelSettings]int{{"gpt-6.2-sol", "low"}: 1})

	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}

	h.startService()

	restarted := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Resume the conversation.")
	expectWorkerTurnSettings(h, restarted, "gpt-6.2-astra/high")
	assertThreadStarts(t, traceDir, map[modelSettings]int{{"gpt-6.2-sol", "low"}: 1, {"gpt-6.2-astra", "high"}: 1})
}

func expectWorkerTurnSettings(h *harness, receipt testReceipt, want string) {
	h.t.Helper()
	result := cliJSON[testRequest](h, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != want {
		h.t.Fatalf("turn result = %+v, want reply %q", result, want)
	}
}

func TestQueuedFollowUpReceiptOmitsTheModelItInheritsAtExecution(t *testing.T) {
	active, release := make(chan struct{}, 1), make(chan struct{})
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(messages) != 0 && messages[len(messages)-1] == "Hold this turn for the queue." {
			select {
			case active <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		conversationReply(w, "settings", "Done.")
	}))
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Hold this turn for the queue.", "--model", "gpt-6.2-sol")
	select {
	case <-active:
	case <-h.context.Done():
		t.Fatal("worker did not start the active turn")
	}

	type receiptWithModel struct {
		testReceipt
		Model string `json:"model"`
	}
	change := cliJSON[receiptWithModel](h, "submit", worker.WorkerID, "--task", "Switch models.", "--model", "gpt-6.2-astra")
	inherit := cliJSON[receiptWithModel](h, "submit", worker.WorkerID, "--task", "Inherit that model.")
	if change.Model != "gpt-6.2-astra" || inherit.Model != "" {
		t.Errorf("queued receipt models = %q and %q, want gpt-6.2-astra and an omitted model", change.Model, inherit.Model)
	}
	close(release)
	if ended := cliJSON[testRequest](h, "wait", inherit.RequestID); ended.Status != "completed" {
		t.Fatalf("queued request did not complete: %+v", ended)
	}
	if status := cliJSON[modelSettings](h, "status", inherit.RequestID); status.Model != change.Model {
		t.Errorf("status model = %q, want %q", status.Model, change.Model)
	}
	workers := cliJSON[core.WorkerList](h, "list").Workers
	if len(workers) != 1 || workers[0].Model != change.Model {
		t.Errorf("list did not report the model the request ran on: %+v", workers)
	}
}

func replyWithModelSettings(w http.ResponseWriter, r *http.Request) {
	var turn struct {
		Model     string
		Reasoning struct{ Effort string }
	}
	if err := json.NewDecoder(r.Body).Decode(&turn); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	conversationReply(w, "settings", fmt.Sprintf("%s/%s", turn.Model, turn.Reasoning.Effort))
}

func TestWorkerModelPickerAppliesToTheNextTurn(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(replyWithModelSettings))
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Start the conversation.",
		"--model", "gpt-6.2-sol", "--effort", "low")
	expectWorkerTurnSettings(h, worker, "gpt-6.2-sol/low")

	terminal := openTerminalAt(h, 20, 50)
	ctx, cancel := context.WithTimeout(h.context, 10*time.Second)
	defer cancel()
	terminal.expectConversation(ctx, t, h.repo)
	// The key needs the conversation, which loads after its header shows.
	terminal.expect(h.context, t, "gpt-6.2-sol/low")
	terminal.typeKeys(t, "\x1b[19~")
	terminal.expect(h.context, t, "Current gpt-6.2-sol · low")
	terminal.expect(h.context, t, "Next gpt-6.2-sol · low")
	terminal.typeKeys(t, "\x1b[C")

	terminal.expect(h.context, t, "Next gpt-6.2-sol · medium")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Model change queued")
	if listed := cliJSON[struct{ Workers []modelSettings }](h, "list"); listed.Workers[0].Effort != "low" {
		t.Fatalf("worker settings changed before a turn: %+v", listed.Workers[0])
	}

	followUp := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Apply the selection.")
	expectWorkerTurnSettings(h, followUp, "gpt-6.2-sol/medium")
	// While a terminal still shows the turn as running, the key opens the
	// restart dialog, and its notice moves the rows the clicks below aim at.
	// A new one starts with the finished turn.
	terminal.detach(h.context, t)
	terminal = openTerminalAt(h, 20, 50)
	terminal.expect(h.context, t, "gpt-6.2-sol/medium")

	offset := len(terminal.contents())
	terminal.typeKeys(t, "\x1b[19~")
	terminal.expectAfter(h.context, t, offset, "Next gpt-6.2-sol · medium")
	terminal.typeKeys(t, "\x1b[<0;14;5M") // Click the low reasoning option.
	terminal.expectAfter(h.context, t, offset, "Next gpt-6.2-sol · low")
	terminal.typeKeys(t, "\x1b[<0;4;20M") // Click Apply in the footer.
	terminal.expectAfter(h.context, t, offset, "Model change queued")

	prioritized := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Use the request settings.",
		"--effort", "high")
	expectWorkerTurnSettings(h, prioritized, "gpt-6.2-sol/high")

	afterPriority := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Keep the request settings.")
	expectWorkerTurnSettings(h, afterPriority, "gpt-6.2-sol/high")
}

func TestWorkerModelPickerUsesVerifiedInheritedSettings(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_TEST_INHERITED_MODEL", "1")
	h := newSessionFixture(t)
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent)
	if reply := cliJSON[testRequest](h, "wait", worker.RequestID); reply.Status != "completed" {
		t.Fatalf("worker request = %+v", reply)
	}

	terminal := openTerminal(h)
	terminal.expectConversation(h.context, t, h.repo)
	terminal.typeKeys(t, "\x05") // Ctrl+E opens the details behind the one-line header.
	terminal.expect(h.context, t, "Model "+otherFixtureModel+" · Reasoning high")
	terminal.typeKeys(t, "\x1b[19~")
	terminal.expect(h.context, t, "Current "+otherFixtureModel+" · high")
	terminal.expect(h.context, t, "Next "+otherFixtureModel+" · high")

	list := cliJSON[struct {
		Workers []struct {
			modelSettings
			Usage struct {
				Effort string `json:"effective_effort"`
			}
		}
	}](h, "list")
	if len(list.Workers) != 1 || list.Workers[0].modelSettings != (modelSettings{}) || list.Workers[0].Usage.Effort != "high" {
		t.Fatalf("worker setting overrides and effective effort = %+v", list.Workers)
	}
}

func TestUnsupportedFollowUpModelLeavesWorkerSettingsIntact(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(replyWithModelSettings))
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Start the conversation.",
		"--model", "gpt-6.2-sol", "--effort", "low")
	expectWorkerTurnSettings(h, worker, "gpt-6.2-sol/low")

	unsupported := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Change the model.",
		"--model", "unsupported-test-model")
	result := cliJSON[testRequest](h, "wait", unsupported.RequestID)
	if result.Status != "failed" || !strings.Contains(result.Error, "unsupported Codex model") {
		t.Fatalf("unsupported model result = %+v", result)
	}

	followUp := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Keep working.")
	expectWorkerTurnSettings(h, followUp, "gpt-6.2-sol/low")

	ultra := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Use ultra reasoning.",
		"--effort", "ultra")
	if result := cliJSON[testRequest](h, "wait", ultra.RequestID); result.Status != "completed" {
		t.Fatalf("ultra reasoning result = %+v", result)
	}
	if status := cliJSON[modelSettings](h, "status", ultra.RequestID); status != (modelSettings{"gpt-6.2-sol", "ultra"}) {
		t.Fatalf("ultra reasoning settings = %+v", status)
	}

	modelOnly := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Use the new model's default.",
		"--model", "gpt-6.2-astra")
	expectWorkerTurnSettings(h, modelOnly, "gpt-6.2-astra/low")
}

func TestCancelingQueuedModelChangeLeavesWorkerSettingsIntact(t *testing.T) {
	const activeTask = "Hold this turn for cancellation."
	modelStarted := make(chan struct{}, 1)
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if len(messages) > 0 && messages[len(messages)-1] == activeTask {
			select {
			case modelStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}

		conversationReply(w, "continued", "The worker continued.")
	}))
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", activeTask,
		"--model", "gpt-6.2-sol", "--effort", "low")
	select {
	case <-modelStarted:
	case <-h.context.Done():
		t.Fatal("worker did not start the active turn")
	}

	queued := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Switch models.",
		"--model", "gpt-6.2-astra", "--effort", "high")
	type requestStatus struct {
		testRequest
		modelSettings
	}
	original := modelSettings{"gpt-6.2-sol", "low"}
	before := cliJSON[requestStatus](h, "status", queued.RequestID)
	if before.Status != "queued" || before.modelSettings != original {
		t.Fatalf("queued model change = %+v", before)
	}

	_ = cliJSON[json.RawMessage](h, "cancel", worker.WorkerID)
	result := cliJSON[requestStatus](h, "status", queued.RequestID)
	if result.Status != "canceled" || result.modelSettings != original {
		t.Fatalf("canceled model change = %+v", result)
	}
}
