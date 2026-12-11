package integration

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// olderBuildCommit is the last build before delivery bundles: the older
// service and the older client of the version skew tests.
const olderBuildCommit = "a0e87f8c48cf9ce0e4063cd48bd38e4c36750846"

var olderBuild struct {
	once sync.Once
	path string
	err  error
}

// olderBinary builds the CLI of olderBuildCommit once per suite run.
func olderBinary(t *testing.T) string {
	t.Helper()
	olderBuild.once.Do(func() {
		directory := filepath.Dir(suiteBinary)
		source := filepath.Join(directory, "older-source")
		archive := filepath.Join(directory, "older-source.tar")
		if olderBuild.err = os.MkdirAll(source, 0o700); olderBuild.err != nil {
			return
		}
		if output, err := exec.Command("git", "-C", "..", "archive", "--format=tar", "-o", archive, olderBuildCommit).CombinedOutput(); err != nil {
			olderBuild.err = fmt.Errorf("git archive %s: %v\n%s", olderBuildCommit, err, output)
			return
		}
		if output, err := exec.Command("tar", "-x", "-f", archive, "-C", source).CombinedOutput(); err != nil {
			olderBuild.err = fmt.Errorf("unpack the older source: %v\n%s", err, output)
			return
		}
		path := filepath.Join(directory, "better-orchestrator-older")
		build := exec.Command("go", "build", "-o", path, "./cmd/better-orchestrator")
		build.Dir = source
		if output, err := build.CombinedOutput(); err != nil {
			olderBuild.err = fmt.Errorf("build the older CLI: %v\n%s", err, output)
			return
		}
		olderBuild.path = path
	})
	if olderBuild.err != nil {
		if strings.Contains(olderBuild.err.Error(), "git archive") {
			t.Skipf("the checkout lacks the older build: %v", olderBuild.err)
		}
		t.Fatal(olderBuild.err)
	}
	return olderBuild.path
}

// withBinary is the harness with another CLI build, for example an older one.
func withBinary(h *harness, binary string) *harness {
	other := *h
	other.binary = binary
	return &other
}

// waitAny runs one wait --any with the given arguments and returns at once,
// without the ack bookkeeping of waitForDelivery.
func waitAny(h *harness, args ...string) deliveryOutput {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.context, 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, h.binary, append([]string{"wait", "--any"}, args...)...)
	command.Env = h.env
	output, err := command.CombinedOutput()
	return deliveryOutput{output: output, err: err}
}

// startWaitAny starts one wait --any with the given arguments in the
// background.
func startWaitAny(h *harness, args ...string) <-chan deliveryOutput {
	ctx, cancel := context.WithTimeout(h.context, 15*time.Second)
	h.t.Cleanup(cancel)
	command := exec.CommandContext(ctx, h.binary, append([]string{"wait", "--any"}, args...)...)
	command.Env = h.env
	outcome := make(chan deliveryOutput, 1)
	go func() {
		defer cancel()
		output, err := command.CombinedOutput()
		outcome <- deliveryOutput{output: output, err: err}
	}()
	return outcome
}

// content is the bundle's result lines without the repeat mark.
func (result deliveryOutput) content() string {
	_, lines, _ := strings.Cut(string(result.output), "\n")
	return strings.ReplaceAll(lines, `,"repeat":true`, "")
}

func (result deliveryOutput) repeat() bool {
	_, lines, _ := strings.Cut(string(result.output), "\n")
	return strings.Count(lines, `"repeat":true`) == strings.Count(lines, "\n") && lines != ""
}

func requireReceipts(t *testing.T, results []testRequest, receipts ...testReceipt) {
	t.Helper()
	if len(results) != len(receipts) {
		t.Fatalf("bundle = %+v, want %d results", results, len(receipts))
	}
	for i, receipt := range receipts {
		if results[i].testReceipt != receipt {
			t.Fatalf("bundle = %+v, want %+v at %d", results, receipt, i)
		}
	}
}

func TestDeliveryBundleHoldsThreeResultsUntilTheReceiverAcksIt(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	var receipts []testReceipt
	for range 3 {
		receipts = append(receipts, cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent))
	}
	for _, receipt := range receipts {
		waitForDeliveryWorkerReady(h, receipt.WorkerID)
	}

	first := waitAny(owner)
	id := first.bundle(t)
	results := first.requests(t)
	if len(results) != 3 || first.repeat() {
		t.Fatalf("first wait = %s, want three results in a new bundle", first.output)
	}

	// The receiver exits before it confirms, or never confirms: every wait
	// without the ID returns the same bundle.
	for range 2 {
		again := waitAny(owner)
		if again.bundle(t) != id || !again.repeat() || again.content() != first.content() {
			t.Fatalf("wait without the ack = %s, want bundle %s again with the same content", again.output, id)
		}
	}

	requireDeliveryWaitBlocked(t, startWaitAny(owner, "--ack", id))
}

func TestDeliveryBundleIsNotExtendedByAResultThatFinishesLater(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, first.WorkerID)
	sent := waitAny(owner)
	requireReceipts(t, sent.requests(t), first)

	later := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, first.WorkerID)
	again := waitAny(owner)
	requireReceipts(t, again.requests(t), first)
	if again.bundle(t) != sent.bundle(t) || !again.repeat() {
		t.Fatalf("late read = %s, want the first bundle unchanged", again.output)
	}

	next := waitAny(owner, "--ack", sent.bundle(t))
	requireReceipts(t, next.requests(t), later)
	if next.bundle(t) == sent.bundle(t) || next.repeat() {
		t.Fatalf("after the ack = %s, want a new bundle", next.output)
	}
}

func TestDeliveryBundleAckOfAnotherConversationIsRefused(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	other := inClaudeConversation(h, deliveryOtherSession)
	started := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	cliJSON[testReceipt](other, "start", "--repo", h.repo, "--task", pendingQuestionTask)
	waitForDeliveryWorkerReady(h, started.WorkerID)
	sent := waitAny(owner)
	requireReceipts(t, sent.requests(t), started)

	refused := waitAny(other, "--ack", sent.bundle(t))
	if refused.err == nil || !strings.Contains(string(refused.output), "never given that ack ID") {
		t.Fatalf("other conversation's ack = %s, %v; want it refused", refused.output, refused.err)
	}
	again := waitAny(owner)
	if again.bundle(t) != sent.bundle(t) || !again.repeat() {
		t.Fatalf("owner's next wait = %s, want the unconfirmed bundle", again.output)
	}
}

func TestDeliveryBundleSurvivesAServiceRestartBetweenSendAndAck(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, first.WorkerID)
	// The service recorded the bundle before it answered; whether the answer
	// reached the client or the service stopped first, it is the same state.
	sent := waitAny(owner)
	requireReceipts(t, sent.requests(t), first)

	h.crash()
	h.startService()
	again := waitAny(owner)
	if again.bundle(t) != sent.bundle(t) || !again.repeat() || again.content() != sent.content() {
		t.Fatalf("after the restart = %s, want %s", again.output, sent.output)
	}

	// No request is in it and in a new bundle.
	next := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, first.WorkerID)
	requireReceipts(t, waitAny(owner, "--ack", sent.bundle(t)).requests(t), next)
}

func TestDeliveryBundleAckAgainAfterARestartWaitsNormally(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, first.WorkerID)
	sent := waitAny(owner)
	requireDeliveryWaitBlocked(t, startWaitAny(owner, "--ack", sent.bundle(t)))

	h.crash()
	h.startService()
	requireDeliveryWaitBlocked(t, startWaitAny(owner, "--ack", sent.bundle(t)))
}

func TestDeliveryBundleLastAckIsAppliedWhenAllWorkersAreClosed(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	started := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, started.WorkerID)
	sent := waitAny(owner)
	cliJSON[core.CloseResult](owner, "close", started.WorkerID)

	// The unconfirmed bundle still comes first.
	if again := waitAny(owner); again.bundle(t) != sent.bundle(t) || !again.repeat() {
		t.Fatalf("wait after the close = %s, want the unconfirmed bundle", again.output)
	}
	for range 2 {
		requireNoOwnedWorkers(t, waitAny(owner, "--ack", sent.bundle(t)))
	}
}

func TestDeliveryBundleResultReachesTheConversationThatTakesTheWorkerOver(t *testing.T) {
	h := newSessionFixture(t)
	first := inClaudeConversation(h, deliveryOwnerSession)
	second := inClaudeConversation(h, deliveryOtherSession)
	started := cliJSON[testReceipt](first, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, started.WorkerID)
	// Conversation A receives the bundle and exits without the ack.
	requireReceipts(t, waitAny(first).requests(t), started)

	followUp := cliJSON[testReceipt](second, "submit", "--worker", started.WorkerID, "--task", independent)
	waitForDeliveryWorkerReady(h, started.WorkerID)
	requireReceipts(t, waitAny(second).requests(t), started, followUp)
}

func TestDeliveryBundleReturnsAQuestionUntilItsAck(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	question := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", pendingQuestionTask)

	sent := waitAny(owner)
	results := sent.requests(t)
	if len(results) != 1 || results[0].testReceipt != question || !strings.Contains(string(sent.output), `"awaiting_answer":true`) {
		t.Fatalf("wait --any = %s, want the question", sent.output)
	}
	if again := waitAny(owner); again.bundle(t) != sent.bundle(t) || !again.repeat() {
		t.Fatalf("wait without the ack = %s, want the question again", again.output)
	}
	// Confirmed and still unanswered: not returned again.
	requireDeliveryWaitBlocked(t, startWaitAny(owner, "--ack", sent.bundle(t)))
}

func TestPrivateSessionAckSurvivesTheSessionsEndAndResume(t *testing.T) {
	h := newSessionFixture(t)
	session := connectSession(h, "bundle-resume", "--session", "bundle-resume")
	receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{"repository": h.repo, "task": pendingQuestionTask})
	input := map[string]any{"request_id": receipt.RequestID, "timeout_seconds": 8}
	question := mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", input)
	if !question.AwaitingAnswer || question.AckID == "" {
		t.Fatalf("private wait = %+v, want the question with an ack_id", question)
	}
	if again := mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", input); !again.AwaitingAnswer || again.AckID != question.AckID {
		t.Fatalf("private wait without the ack = %+v, want the same question", again)
	}

	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	session = connectSession(h, "bundle-resume", "--session", "bundle-resume")
	input["ack"] = question.AckID
	resumed := mcpJSON[core.CoordinatorRequest](h, session, "wait_for_reply", input)
	if resumed.Status != "interrupted" {
		t.Fatalf("wait with the ack after the resume = %+v, want the interrupted request", resumed)
	}
	input["ack"] = "ack_neverissued"
	refused, err := session.CallTool(h.context, &mcp.CallToolParams{Name: "wait_for_reply", Arguments: input})
	if err != nil || !refused.IsError {
		t.Fatalf("unknown ack = %+v, %v; want it refused", refused, err)
	}
}

func TestOlderClientsWaitAnyIsDeliveredOnSendByTheNewService(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	older := withBinary(owner, olderBinary(t))
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, first.WorkerID)

	delivered := waitAny(older)
	if delivered.err != nil || strings.HasPrefix(string(delivered.output), "bundle:") || !strings.Contains(string(delivered.output), first.RequestID) {
		t.Fatalf("older wait --any = %s, %v; want the result as before", delivered.output, delivered.err)
	}
	// Delivered on send: no bundle is kept for it, not even for a newer client.
	pending := startWaitAny(owner)
	requireDeliveryWaitBlocked(t, pending)

	// The older client skips a result in a newer client's unconfirmed bundle.
	next := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", independent)
	requireReceipts(t, (<-pending).requests(t), next)
	requireDeliveryWaitBlocked(t, startWaitAny(older))
}

func TestOlderClientsWaitForReplyReturnsAQuestionOnceAndThenBlocks(t *testing.T) {
	h := newSessionFixture(t)
	owner := inClaudeConversation(h, deliveryOwnerSession)
	older := withBinary(owner, olderBinary(t))
	session := connectMCP(older)
	receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", pendingQuestionTask)

	input := map[string]any{"request_id": receipt.RequestID, "timeout_seconds": 8}
	if first := mcpJSON[core.CoordinatorRequest](older, session, "wait_for_reply", input); !first.AwaitingAnswer || first.AckID != "" {
		t.Fatalf("older wait_for_reply = %+v, want the question without an ack ID", first)
	}
	input["timeout_seconds"] = 1
	if again := mcpJSON[core.CoordinatorRequest](older, session, "wait_for_reply", input); !again.WaitTimedOut || again.AwaitingAnswer {
		t.Fatalf("older wait_for_reply again = %+v, want it to block", again)
	}
}

func TestOlderClientsWaitForReplyReturnsAStallOnceAndThenBlocks(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_SILENCE_THRESHOLD", "0")
	t.Setenv("BETTER_ORCHESTRATOR_STALL_LIMIT", "2s")
	wait, release := holdUntilReleased(t)
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		wait()
		scriptedReply(w, r)
	}))
	defer release()
	owner := inClaudeConversation(h, deliveryOwnerSession)
	older := withBinary(owner, olderBinary(t))
	session := connectMCP(older)
	receipt := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", "Review this repository.")

	input := map[string]any{"request_id": receipt.RequestID, "timeout_seconds": 30}
	if first := mcpJSON[core.CoordinatorRequest](older, session, "wait_for_reply", input); first.Stalled == nil || first.AckID != "" {
		t.Fatalf("older wait_for_reply = %+v, want the stall without an ack ID", first)
	}
	input["timeout_seconds"] = 1
	if again := mcpJSON[core.CoordinatorRequest](older, session, "wait_for_reply", input); !again.WaitTimedOut {
		t.Fatalf("older wait_for_reply again = %+v, want it to block", again)
	}
}

func TestNewClientAgainstAnOlderServiceWorksWithoutBundlesAndNamesTheUpdate(t *testing.T) {
	h := newSessionFixture(t)
	h.crash()
	older := withBinary(h, olderBinary(t))
	older.startService()
	owner := inClaudeConversation(h, deliveryOwnerSession)
	first := cliJSON[testReceipt](owner, "start", "--repo", h.repo, "--task", independent)
	waitForDeliveryWorkerReady(h, first.WorkerID)

	stdout, stderr, err := cliOutput(owner, "wait", "--any")
	if err != nil || strings.HasPrefix(stdout, "bundle:") || !strings.Contains(stdout, first.RequestID) ||
		!strings.Contains(stderr, "better-orchestrator update") {
		t.Fatalf("wait --any against an older service = %q, %q, %v; want the result and a note naming the update", stdout, stderr, err)
	}

	question := cliJSON[testReceipt](owner, "submit", "--worker", first.WorkerID, "--task", pendingQuestionTask)
	event := cliJSON[core.CoordinatorRequest](owner, "wait", question.RequestID, "--timeout", "8")
	if !event.AwaitingAnswer || event.AckID != "" {
		t.Fatalf("single wait against an older service = %+v, want the question without an ack ID", event)
	}
}
