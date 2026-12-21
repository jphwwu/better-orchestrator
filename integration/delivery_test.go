package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	deliveryOwnerSession = "39a5211b-6257-4ee7-9e13-cdc133e85319"
	deliveryOtherSession = "450ed6e0-76c7-4e53-a894-8e17a4d4b879"
)

func TestDeliveryReturnsTheFinishedRequestToTheWorkerOwner(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	started := cliJSON[testReceipt](owner, "start", "--repo", owner.repo, "--task", independent)

	results := waitForDelivery(owner)
	if len(results) != 1 || results[0].testReceipt != started || results[0].Status != "completed" || results[0].Reply != "Independent session ready." {
		t.Fatalf("delivery = %+v, want the completed request %s", results, started.RequestID)
	}
}

func TestDeliveryReturnsAllFinishedRequestsOnlyToTheirWorkerOwner(t *testing.T) {
	h := newSessionFixture(t)
	owner := inCodexThread(h, deliveryOwnerSession)
	other := inCodexThread(h, deliveryOtherSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	followUp := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
	otherRequest := cliJSON[testReceipt](other, "start", "--repo", h.repo, "--task", independent)
	ownerless := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent)
	for _, receipt := range []testReceipt{followUp, otherRequest, ownerless} {
		waitForDeliveryWorkerReady(h, receipt.WorkerID)
	}

	results := waitForDelivery(owner)
	if len(results) != 2 || results[0].testReceipt != first || results[1].testReceipt != followUp {
		t.Fatalf("owner received %+v, want %s and %s", results, first.RequestID, followUp.RequestID)
	}
	requireDelivery(t, waitForDelivery(other), otherRequest, "completed")
}

func TestDeliveryRejectsWaitsWithoutAConversationOrOwnedWorkers(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)

	for _, test := range []struct {
		sessionID string
		message   string
	}{
		{"", "requires one conversation ID"},
		{deliveryOtherSession, "owns no workers"},
	} {
		ctx, cancel := context.WithTimeout(h.context, eventDeadline)
		output, err := deliveryCommand(ctx, inClaudeConversation(h, test.sessionID)).CombinedOutput()
		cancel()
		if err == nil || !strings.Contains(string(output), test.message) {
			t.Errorf("wait --any = %q, %v, want error containing %q", output, err, test.message)
		}
	}
}

func TestDeliveryRoutesSharedMCPStartsAndSubmissionsToTheCallingConversation(t *testing.T) {
	h := newSessionFixture(t)
	owner := inCodexThread(h, deliveryOwnerSession)
	other := inClaudeConversation(h, deliveryOtherSession)
	ownerMCP := connectMCP(owner)
	otherMCP := connectMCP(other)

	started := mcpJSON[testReceipt](owner, ownerMCP, "start_worker", map[string]any{
		"repository": h.repo, "task": independent,
	})
	requireDelivery(t, waitForDelivery(owner), started, "completed")

	ownerless := cliJSON[testReceipt](inClaudeConversation(h, ""), "start", "--repo", h.repo, "--task", independent)
	cliJSON[testRequest](h, "wait", ownerless.RequestID)
	followUp := mcpJSON[testReceipt](other, otherMCP, "submit_request", map[string]any{
		"worker_id": ownerless.WorkerID, "task": independent,
	})
	waitForDeliveryWorkerReady(h, ownerless.WorkerID)
	requireReceipts(t, waitForDelivery(other), ownerless, followUp)
}

func TestDeliveryGivesTwoWaitsOfOneConversationTheSameBundleAndNoResultTwice(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	question := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", pendingQuestionTask)
	pollUntil(t, func() bool {
		status := cliJSON[core.RequestStatus](owner, "status", question.RequestID)
		return len(status.Questions) == 1 && status.Questions[0].State == "pending"
	})

	event := cliJSON[core.CoordinatorRequest](owner, "wait", question.RequestID)
	if !event.AwaitingAnswer || event.AckID == "" {
		t.Fatalf("first wait did not return the question with an ack ID: %+v", event)
	}
	// The single wait's ack ID also confirms the question for wait --any.
	owner.readAck(event.AckID)

	first, second := startDeliveryWait(owner), startDeliveryWait(owner)
	requireDeliveryWaitBlocked(t, first)
	requireDeliveryWaitBlocked(t, second)
	cliJSON[cancelReceipt](owner, "cancel", question.WorkerID)

	// One wait gets the new bundle; the other, which wakes with it, gets the
	// same unconfirmed bundle marked repeat. Either may print first.
	sent, repeated := <-first, <-second
	if strings.Contains(string(sent.output), `"repeat":true`) {
		sent, repeated = repeated, sent
	}
	requireDelivery(t, sent.requests(t), question, "canceled")

	if repeated.bundle(t) != sent.bundle(t) || !strings.Contains(string(repeated.output), `"repeat":true`) {
		t.Fatalf("second wait = %s, want bundle %s again", repeated.output, sent.bundle(t))
	}
	requireDelivery(t, repeated.requests(t), question, "canceled")
	next := cliJSON[testReceipt](owner, "submit", "--worker", question.WorkerID, "--task", independent)
	requireDelivery(t, waitForDelivery(owner), next, "completed")
}

func TestDeliveryWaitsThroughApprovalUntilTheRequestFinishes(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", binary)
	h := newHarness(t, http.NotFoundHandler())
	commitInitialFile(h)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--role", "writing", "--ask-approvals", "--task", "Request approval.")
	terminal := openTerminal(h)
	terminal.expect(h.context, t, "F4 review")
	requireApprovalState(h, receipt, "pending")

	waiting := startDeliveryWait(owner)
	requireDeliveryWaitBlocked(t, waiting)
	terminal.typeKeys(t, "\x1bOS") // F4
	terminal.expect(h.context, t, "Update fixture")
	terminal.typeKeys(t, "a")
	requireDelivery(t, (<-waiting).requests(t), receipt, "completed")
}

func TestDeliveryIncludesFailedRequestsAndFailedWorkerStarts(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	other := inClaudeConversation(h, deliveryOtherSession)
	failed := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", failedUsageTask)
	result := requireDelivery(t, waitForDelivery(owner), failed, "failed")
	if !strings.Contains(result.Error, "Intentional fixture failure.") {
		t.Fatalf("failed request = %+v", result)
	}

	// A writing worker needs a committed HEAD. The harness repository is empty.
	startupFailure := cliJSON[testReceipt](other, "start", "--repo", h.repo, "--role", "writing", "--task", independent)
	result = requireDelivery(t, waitForDelivery(other), startupFailure, "failed")
	workers := cliJSON[core.WorkerList](other, "list")
	if result.Error == "" || slices.ContainsFunc(workers.Workers, func(worker core.Worker) bool { return worker.ID == startupFailure.WorkerID }) {
		t.Fatalf("startup result = %+v, workers = %+v", result, workers)
	}
}

func TestDeliverySurvivesRestartAndIncludesTheInterruptedRequest(t *testing.T) {
	const ownerHash = "fa25ff892451349b41e6ae"
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	finished := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, finished.WorkerID)
	active := cliJSON[testReceipt](owner, "submit", "--worker", finished.WorkerID, "--task", pendingQuestionTask)
	pollUntil(t, func() bool {
		status := cliJSON[core.RequestStatus](owner, "status", active.RequestID)
		return len(status.Questions) == 1 && status.Questions[0].State == "pending"
	})

	h.crash()
	for _, receipt := range []testReceipt{finished, active} {
		data, err := os.ReadFile(filepath.Join(h.stateDir, "worker."+receipt.WorkerID+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), deliveryOwnerSession) || !strings.Contains(string(data), ownerHash) {
			t.Fatalf("stored worker %s should contain only the hashed owner ID", receipt.WorkerID)
		}
	}
	h.startService()

	results := waitForDelivery(owner)
	if len(results) != 2 || results[0].testReceipt != finished || results[0].Status != "completed" || results[1].testReceipt != active || results[1].Status != "interrupted" {
		t.Fatalf("delivery after restart = %+v, want completed %s and interrupted %s", results, finished.RequestID, active.RequestID)
	}
}

func TestDeliverySkipsOnlyConfirmedResultsEvenAfterRestart(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	result := cliJSON[core.CoordinatorRequest](owner, "wait", first.RequestID)
	if result.Status != "completed" || result.AckID == "" {
		t.Fatalf("wait = %+v", result)
	}
	second := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, second.WorkerID)
	if result := cliJSON[testRequest](owner, "status", second.RequestID); result.Status != "completed" {
		t.Fatalf("status = %+v", result)
	}
	third := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
	cliJSON[core.DeliveryAck](owner, "ack", result.AckID)
	waitForDeliveryWorkerReady(h, third.WorkerID)
	requireReceipts(t, waitForDelivery(owner), second, third)

	h.crash()
	h.startService()
	next := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
	requireDelivery(t, waitForDelivery(owner), next, "completed")
}

func TestDeliveryAdoptsAnOwnerlessWorkerWithoutReplayingLegacyHistory(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	outsideClaude := inClaudeConversation(h, "")
	legacy := cliJSON[testReceipt](outsideClaude, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, legacy.WorkerID)
	undelivered := cliJSON[testReceipt](outsideClaude, "submit", "--worker", legacy.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, legacy.WorkerID)
	h.crash()

	path := filepath.Join(h.stateDir, legacy.RequestID+".json")
	editHistorySection(t, path, "", func(fields map[string]json.RawMessage) {
		delete(fields, "delivered")
	})
	h.startService()

	current := cliJSON[testReceipt](owner, "submit", "--worker", legacy.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, legacy.WorkerID)
	results := waitForDelivery(owner)
	if len(results) != 2 || results[0].testReceipt != undelivered || results[1].testReceipt != current {
		t.Fatalf("adopting owner received %+v, want %s and %s", results, undelivered.RequestID, current.RequestID)
	}
}

func TestDeliveryDoesNotReplayAnInterruptedLegacyRequestAfterAdoption(t *testing.T) {
	h := newSessionFixture(t)
	outsideClaude := inClaudeConversation(h, "")
	started := cliJSON[testReceipt](outsideClaude, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, started.WorkerID)
	legacy := cliJSON[testReceipt](outsideClaude, "submit", "--worker", started.WorkerID, "--task", pendingQuestionTask)
	pollUntil(t, func() bool {
		status := cliJSON[core.RequestStatus](outsideClaude, "status", legacy.RequestID)
		return len(status.Questions) == 1 && status.Questions[0].State == "pending"
	})

	h.crash()
	// The older service had already delivered the finished first request, even
	// though no conversation owned it. Recreate that historical record so the
	// test isolates the interrupted legacy request's missing delivered flag.
	editHistorySection(t, filepath.Join(h.stateDir, started.RequestID+".json"), "", func(fields map[string]json.RawMessage) {
		fields["delivered"] = json.RawMessage("true")
	})
	path := filepath.Join(h.stateDir, legacy.RequestID+".json")
	editHistorySection(t, path, "", func(fields map[string]json.RawMessage) {
		delete(fields, "delivered")
	})
	h.startService()

	owner := inClaudeConversation(h, deliveryOwnerSession)
	current := cliJSON[testReceipt](owner, "submit", "--worker", started.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, started.WorkerID)
	requireDelivery(t, waitForDelivery(owner), current, "completed")
}

func TestDeliveryKeepsTheNewWorkerOwnerForTUIRequestsAndLeavesTheResultUnread(t *testing.T) {
	h := newSessionFixture(t)
	formerOwner := inClaudeConversation(h, deliveryOwnerSession)
	owner := inClaudeConversation(h, deliveryOtherSession)
	started := cliJSON[testReceipt](formerOwner, "start", "--repo", h.repo, "--task", independent)
	requireDelivery(t, waitForDelivery(formerOwner), started, "completed")
	terminal := openTerminalAt(formerOwner, 22, 60)
	terminal.expect(h.context, t, "•1")
	terminal.typeKeys(t, "\x1bOR") // F3
	pollUntil(t, func() bool {
		return cliJSON[core.RequestStatus](owner, "status", started.RequestID).ResultRead
	})

	// The former owner confirms the first bundle before the takeover.
	cliJSON[core.DeliveryAck](formerOwner, "ack", formerOwner.nextAck())
	takeover := cliJSON[testReceipt](owner, "submit", "--worker", started.WorkerID, "--task", independent)
	requireDelivery(t, waitForDelivery(owner), takeover, "completed")
	terminal.expect(h.context, t, "Independent session still available.")
	terminal.typeKeys(t, independent+"\r")
	results := waitForDelivery(owner)
	if len(results) != 1 || results[0].WorkerID != started.WorkerID || results[0].Sender != "user" || results[0].Status != "completed" {
		t.Fatalf("delivery of the user's request = %+v", results)
	}
	if status := cliJSON[core.RequestStatus](owner, "status", results[0].RequestID); status.ResultRead {
		t.Fatalf("delivery marked the user's result read: %+v", status)
	}
	requireNoOwnedWorkers(t, <-startDeliveryWait(formerOwner))
}

func inClaudeConversation(h *harness, sessionID string) *harness {
	conversation := *h
	conversation.env = append(slices.Clone(h.env), "CLAUDE_CODE_SESSION_ID="+sessionID, "CODEX_THREAD_ID=")
	return &conversation
}

func inCodexThread(h *harness, threadID string) *harness {
	conversation := *h
	conversation.env = append(slices.Clone(h.env), "CODEX_THREAD_ID="+threadID, "CLAUDE_CODE_SESSION_ID=")
	return &conversation
}

func waitForDelivery(h *harness) []testRequest {
	h.t.Helper()
	return (<-startDeliveryWait(h)).requests(h.t)
}

// conversation names the conversation a harness copy calls from.
func (h *harness) conversation() string {
	var claude, codex string
	for _, variable := range h.env {
		if value, found := strings.CutPrefix(variable, "CLAUDE_CODE_SESSION_ID="); found {
			claude = value
		}
		if value, found := strings.CutPrefix(variable, "CODEX_THREAD_ID="); found {
			codex = value
		}
	}
	return "claude:" + claude + " codex:" + codex
}

// nextAck is the ID the conversation's next wait passes as --ack.
func (h *harness) nextAck() string {
	if h.acks == nil {
		return ""
	}
	ack, _ := h.acks.Load(h.conversation())
	id, _ := ack.(string)
	return id
}

// readAck records the ID a wait of the conversation returned, so that its
// next wait confirms it.
func (h *harness) readAck(id string) {
	if id != "" && h.acks != nil {
		h.acks.Store(h.conversation(), id)
	}
}

type deliveryOutput struct {
	output []byte
	err    error
	// read records the bundle ID once the output was read.
	read func(string)
}

// bundle returns the ID on the first line of a wait --any.
func (result deliveryOutput) bundle(t *testing.T) string {
	t.Helper()
	first, _, _ := strings.Cut(string(result.output), "\n")
	id, found := strings.CutPrefix(first, "bundle: ")
	if result.err != nil || !found || id == "" {
		t.Fatalf("wait --any printed no bundle line: %v\n%s", result.err, result.output)
	}
	return id
}

func (result deliveryOutput) requests(t *testing.T) []testRequest {
	t.Helper()
	if result.err != nil {
		t.Fatalf("wait --any: %v\n%s", result.err, result.output)
	}

	id := result.bundle(t)
	if result.read != nil {
		result.read(id)
	}
	_, lines, _ := strings.Cut(strings.TrimSuffix(string(result.output), "\n"), "\n")
	var results []testRequest
	for line := range strings.SplitSeq(lines, "\n") {
		var request testRequest
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatalf("decode delivery line %q: %v", line, err)
		}

		results = append(results, request)
	}

	return results
}

func startDeliveryWait(h *harness) <-chan deliveryOutput {
	ctx, cancel := context.WithTimeout(h.context, eventDeadline)
	h.t.Cleanup(cancel)
	command := deliveryCommand(ctx, h)
	outcome := make(chan deliveryOutput, 1)
	go func() {
		defer cancel()
		output, err := command.CombinedOutput()
		outcome <- deliveryOutput{output, err, h.readAck}
	}()
	return outcome
}

// deliveryCommand is the conversation's wait --any, which confirms the last
// bundle the conversation read.
func deliveryCommand(ctx context.Context, h *harness) *exec.Cmd {
	args := waitAnyArgs(h)
	if ack := h.nextAck(); ack != "" {
		args = append(args, "--ack", ack)
	}
	command := exec.CommandContext(ctx, h.binary, args...)
	command.Env = h.env
	return command
}

func requireDeliveryWaitBlocked(t *testing.T, outcome <-chan deliveryOutput) {
	t.Helper()
	select {
	case result := <-outcome:
		t.Fatalf("wait --any returned before a request finished: %q, %v", result.output, result.err)
	case <-time.After(250 * time.Millisecond):
	}
}

func requireDelivery(t *testing.T, results []testRequest, receipt testReceipt, status string) testRequest {
	t.Helper()
	if len(results) != 1 || results[0].testReceipt != receipt || results[0].Status != status {
		t.Fatalf("delivery = %+v, want request %s with status %q", results, receipt.RequestID, status)
	}
	return results[0]
}

func waitForDeliveryWorkerReady(h *harness, workerID string) {
	h.t.Helper()
	pollUntil(h.t, func() bool {
		workers := cliJSON[core.WorkerList](h, "list")
		return slices.ContainsFunc(workers.Workers, func(worker core.Worker) bool { return worker.ID == workerID && worker.Status == "ready" })
	})
}
