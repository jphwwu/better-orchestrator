package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	sendNowTask            = "Run the long check and then report."
	sendNowMessage         = "Also name the second approach in your report."
	sendNowReply           = "Report with the second approach."
	sendNowUnconfirmedTask = "Withhold the Send now acknowledgement."
)

type sendNowReceipt struct {
	testReceipt
	SentIntoRunningRequest bool `json:"sent_into_running_request"`
}

type sentNowRequest struct {
	testRequest
	SentNow []struct {
		Text   string `json:"text"`
		Sender string `json:"sender"`
	} `json:"sent_now"`
	ToolGroups []sentNowStep `json:"tool_groups"`
}

type sentNowStep struct {
	Kind string `json:"kind"`
	Call string `json:"call"`
}

// sendNowModel scripts the model: the task runs a command that takes a few
// seconds, and the answer after it names the message sent now only when the
// turn's next model call carried it.
func sendNowModel(calls *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil || len(messages) == 0 {
			http.Error(w, "expected an active request", http.StatusBadRequest)
			return
		}

		switch calls.Add(1) {
		case 1:
			cancelCommand(w, "long-check", `{"cmd":"sleep 5; printf checked","login":false,"yield_time_ms":20000}`)
		default:
			if slices.Contains(messages, sendNowMessage) {
				conversationReply(w, "with-message", sendNowReply)
			} else {
				conversationReply(w, "without-message", "The message sent now did not reach this turn.")
			}
		}
	}
}

// A message sent now reaches the running Codex turn: the turn goes on and
// its next model call carries the message, the request records it as a
// step, and no request is recorded for it.
func TestSendNowReachesTheRunningCodexTurn(t *testing.T) {
	for _, via := range []string{"CLI", "MCP"} {
		t.Run(via, func(t *testing.T) {
			var calls atomic.Int32
			h := newHarness(t, sendNowModel(&calls))
			first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", sendNowTask)
			pollUntil(t, func() bool { return calls.Load() >= 1 })

			var receipt sendNowReceipt
			if via == "CLI" {
				receipt = cliJSON[sendNowReceipt](h, "submit", "--worker", first.WorkerID, "--task", sendNowMessage, "--now")
			} else {
				receipt = mcpJSON[sendNowReceipt](h, connectMCP(h), "submit_request", map[string]any{
					"worker_id": first.WorkerID, "task": sendNowMessage, "delivery": "now",
				})
			}
			if receipt.RequestID != first.RequestID || !receipt.SentIntoRunningRequest {
				t.Fatalf("receipt = %+v, want the running request %s", receipt, first.RequestID)
			}

			result := cliJSON[sentNowRequest](h, "wait", first.RequestID, "--tool-groups")
			if result.Status != "completed" || result.Reply != sendNowReply {
				t.Fatalf("request = %+v, want the turn to go on with the message", result.testRequest)
			}
			if len(result.SentNow) != 1 || result.SentNow[0].Text != sendNowMessage {
				t.Fatalf("sent_now = %+v", result.SentNow)
			}
			if !slices.Contains(result.ToolGroups, sentNowStep{Kind: "message sent now", Call: sendNowMessage}) {
				t.Fatalf("steps = %+v, want the message sent now", result.ToolGroups)
			}
			if workers := cliJSON[core.WorkerList](h, "list"); len(workers.Workers) != 1 || len(workers.Workers[0].RequestIDs) != 1 {
				t.Fatalf("workers = %+v, want one request", workers)
			}
		})
	}
}

func TestCLISubmitRunKeepsAnUnknownSendNowIDAfterTheTurnEnds(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	const label = "Release audit"
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--run", label, "--task", sendNowUnconfirmedTask)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", first.RequestID).Reply == partialReply
	})
	args := []string{"submit", "--run", label, "--task", independent, "--submission-id", "unconfirmed"}
	requireUnknown := func(extra ...string) {
		t.Helper()
		out, stderr, err := cliOutput(h, append(slices.Clone(args), extra...)...)
		if err == nil || !strings.Contains(out, core.ErrSendNowUnknown.Error()) || !strings.Contains(out, "new submission ID") {
			t.Fatalf("run submit = %s, stderr = %s, error = %v, want unknown outcome", out, stderr, err)
		}
	}
	requireUnknown("--now")
	cliJSON[core.CancelResult](h, "cancel", first.WorkerID)
	if ended := cliJSON[testRequest](h, "wait", first.RequestID); ended.Status != "canceled" {
		t.Fatalf("held turn ended with %s, want canceled", ended.Status)
	}
	requireUnknown("--now")
	requireUnknown()
	workers := cliJSON[core.WorkerList](h, "list")
	if len(workers.Workers) != 1 || !slices.Equal(workers.Workers[0].RequestIDs, []string{first.RequestID}) {
		t.Fatalf("retries changed the worker's requests: %+v", workers)
	}
}

// A service that crashes while it hands a message over answers nobody. The
// restarted service still knows the submission ID, so the retry of the lost
// answer reports the outcome unknown and sends nothing.
func TestSendNowCutOffByACrashIsNotSentAgain(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", sendNowUnconfirmedTask)
	pollUntil(t, func() bool {
		return cliJSON[testRequest](h, "status", first.RequestID).Reply == partialReply
	})
	args := []string{"submit", "--worker", first.WorkerID, "--task", independent, "--now", "--submission-id", "cut-off"}
	cutOff := h.command(args...)
	if err := cutOff.Start(); err != nil {
		t.Fatal(err)
	}
	// The record holds the message before the runtime gets it.
	pollUntil(t, func() bool {
		record, err := os.ReadFile(filepath.Join(h.stateDir, first.RequestID+".json"))
		return err == nil && strings.Contains(string(record), "unsettled_sent_now")
	})
	h.crash()
	if err := cutOff.Wait(); err == nil {
		t.Fatal("send now succeeded although the service crashed before the runtime confirmed it")
	}
	h.startService()

	out, stderr, err := cliOutput(h, args...)
	if err == nil || !strings.Contains(stderr, core.ErrSendNowUnknown.Error()) || !strings.Contains(stderr, "new submission ID") {
		t.Fatalf("retry = %s, stderr = %s, error = %v, want unknown outcome", out, stderr, err)
	}
	workers := cliJSON[core.WorkerList](h, "list")
	if len(workers.Workers) != 1 || !slices.Equal(workers.Workers[0].RequestIDs, []string{first.RequestID}) {
		t.Fatalf("the retry changed the worker's requests: %+v", workers)
	}
}

// A coordinating agent cannot send now to the worker of another conversation
// or of one it cannot name; nothing reaches the turn.
func TestSendNowRefusesWorkersOfAnotherConversation(t *testing.T) {
	h := newSessionFixture(t)
	caller := inCodexThread(h, deliveryOwnerSession)
	session := connectSession(caller, "Caller", "--shared")
	foreign := inClaudeConversation(h, deliveryOtherSession)

	for _, tc := range []struct {
		name    string
		caller  *harness
		refusal string
	}{
		{"worker of another conversation", caller, "worker belongs to another conversation"},
		{"caller without conversation", h, "worker belongs to a conversation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := cliJSON[testReceipt](foreign, "start", "--repo", h.repo, "--task", missingAckTask)
			pollUntil(t, func() bool {
				return cliJSON[testRequest](foreign, "status", receipt.RequestID).Reply == partialReply
			})

			output, err := tc.caller.command("submit", "--worker", receipt.WorkerID, "--task", "Also this.", "--now").CombinedOutput()
			if err == nil || !strings.Contains(string(output), tc.refusal) {
				t.Fatalf("CLI send now = %q, %v, want a refusal %q", output, err, tc.refusal)
			}
			if tc.caller == caller {
				expectMCPRequestError(h, session, "submit_request", map[string]string{
					"worker_id": receipt.WorkerID, "task": "Also this.", "delivery": "now",
				}, tc.refusal)
			}
			if status := cliJSON[sentNowRequest](foreign, "status", receipt.RequestID); status.Status != "working" || len(status.SentNow) != 0 {
				t.Fatalf("a refused message changed the request: %+v", status)
			}
		})
	}
}

// Codex reads a message it took while the turn's last model call was already
// under way: the turn does not end with it unread but calls the model again,
// and that answer is the request's reply.
func TestSendNowJustBeforeTheCodexTurnEndsIsRead(t *testing.T) {
	var calls atomic.Int32
	answering, sent := make(chan struct{}), make(chan struct{})
	h := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messages, err := modelUserMessages(r)
		if err != nil || len(messages) == 0 {
			http.Error(w, "expected an active request", http.StatusBadRequest)
			return
		}
		switch {
		case calls.Add(1) == 1:
			close(answering)
			<-sent
			conversationReply(w, "first", "The answer without the message.")
		case slices.Contains(messages, sendNowMessage):
			conversationReply(w, "with-message", sendNowReply)
		default:
			conversationReply(w, "without-message", "The message sent now did not reach this turn.")
		}
	}))
	first := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", sendNowTask)
	<-answering

	receipt := cliJSON[sendNowReceipt](h, "submit", "--worker", first.WorkerID, "--task", sendNowMessage, "--now")
	close(sent)
	if !receipt.SentIntoRunningRequest {
		t.Fatalf("receipt = %+v", receipt)
	}
	result := cliJSON[sentNowRequest](h, "wait", first.RequestID)
	if result.Status != "completed" || result.Reply != sendNowReply || calls.Load() != 2 {
		t.Fatalf("request = %+v after %d model calls, want Codex to read the message in another call", result.testRequest, calls.Load())
	}
}
