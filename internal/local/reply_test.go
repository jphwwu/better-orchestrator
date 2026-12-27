package local

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestTargetedTextRepliesReportOnlyChecksThatDidNotPass(t *testing.T) {
	const id = "request_checked"
	const reply = "Implemented."
	for _, test := range []struct {
		check  core.CheckRun
		notice string
	}{
		{core.CheckRun{Status: "failed", Commands: []core.CheckCommandResult{{Command: "make test", ExitCode: 3, Output: "broken"}}},
			"\n\n[Check failed: make test, exit 3\nbroken\n]"},
		{core.CheckRun{Status: "skipped", Error: "worktree held"}, "\n\n[Check skipped: worktree held\n]"},
		{core.CheckRun{Status: "error", Error: "runner unavailable"}, "\n\n[Check could not run: runner unavailable\n]"},
		{core.CheckRun{Status: "passed", Commands: []core.CheckCommandResult{{Command: "make test", Output: "ok"}}}, ""},
	} {
		t.Run(test.check.Status, func(t *testing.T) {
			state := t.TempDir()
			request := core.Request{
				Receipt: core.Receipt{RequestID: id, WorkerID: "worker_checked"},
				Status:  "completed", Reply: reply, Check: &test.check,
			}
			record, err := json.Marshal(map[string]any{
				"worker":  core.Worker{ID: request.WorkerID, Role: "read-only"},
				"request": request,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, id+".json"), record, 0600); err != nil {
				t.Fatal(err)
			}
			service, err := core.NewService(t.Context(), state, "", "")
			if err != nil {
				t.Fatal(err)
			}

			handler := serverFor(service, coordinator).Handler
			client := clientForDirectory(state, coordinator)
			client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				return response.Result(), nil
			})

			waited, err := client.WaitReply(t.Context(), id, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			read, err := client.ReadReply(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			want := WaitReplyResult{Status: "completed", Reply: reply + test.notice}
			if waited != want || read != want {
				t.Fatalf("wait = %+v, read = %+v, want %+v", waited, read, want)
			}
			status, err := client.Status(t.Context(), id, false)
			if err != nil || status.Reply != reply || status.Check == nil || status.Check.Status != test.check.Status || status.ResultRead {
				t.Fatalf("structured status = %+v, %v, want the original reply and check and an unread TUI result", status, err)
			}
		})
	}
}

func TestTextReplyReadsOlderWireFormatsOnce(t *testing.T) {
	const reply = "Implemented."
	const withNotice = reply + "\n\n[Check failed: make test, exit 3\nbroken\n]"
	for _, test := range []struct {
		name string
		wire string
		want string
	}{
		{"prepared reply", `{"status":"completed","reply":"Implemented.\n\n[Check failed: make test, exit 3\nbroken\n]"}`, withNotice},
		{"separate check", `{"status":"completed","reply":"Implemented.","check":{"status":"failed","commands":[{"command":"make test","exit_code":3,"output":"broken"}]}}`, withNotice},
		{"no check", `{"status":"completed","reply":"Implemented."}`, reply},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := clientForDirectory(t.TempDir(), coordinator)
			client.http.Transport = autostartProbe(func(*http.Request) (*http.Response, error) {
				response := httptest.NewRecorder()
				_, _ = response.WriteString(test.wire)
				return response.Result(), nil
			})
			waited, err := client.WaitReply(t.Context(), "request_old", nil, "")
			if err != nil {
				t.Fatal(err)
			}
			read, err := client.ReadReply(t.Context(), "request_old")
			if err != nil {
				t.Fatal(err)
			}
			if waited.Reply != test.want || read.Reply != test.want {
				t.Fatalf("wait = %q, read = %q, want %q", waited.Reply, read.Reply, test.want)
			}
		})
	}
}

func TestAbortedTextWaitLeavesTheResultAvailableToLaterReaders(t *testing.T) {
	handler := finishedRequestService(t)
	const path = "/v2/wait/request_one?reply_only=true&stall_events=true&confirm=true"
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	request.Header.Set(workerOwnerHeader, "conversation")
	func() {
		defer func() {
			if aborted := recover(); aborted != http.ErrAbortHandler {
				t.Fatalf("aborted wait = %v, want the connection closed", aborted)
			}
		}()
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}()

	var pending BundleResponse
	response := postDeliveryWait(t, handler, "?confirm=true")
	if err := json.Unmarshal(response.Body.Bytes(), &pending); err != nil || len(pending.Results) != 1 {
		t.Fatalf("delivery after an aborted wait = %s, error %v", response.Body.String(), err)
	}
	for _, route := range []string{path, "/status/request_one?reply_only=true"} {
		var reply WaitReplyResult
		response := serveWait(t, handler, http.MethodGet, route)
		if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil || reply.Status != "completed" || reply.Reply != "Done." {
			t.Fatalf("later read %s = %s, error %v", route, response.Body.String(), err)
		}
	}
}

// The text reply carries what the coordinating agent must know beside the
// reply: the step limit's outcome and the context loss of an interrupt.
func TestTextReplyCarriesTheStepLimitAndTheContextLoss(t *testing.T) {
	const id = "request_limited"
	state := t.TempDir()
	limit := &core.StepLimit{MaxSteps: 3, Outcome: core.StepLimitAsked, Note: "The worker was asked once."}
	loss := &core.ContextLoss{Reason: "the process ended", ResendRequestID: "request_before", Notice: "Send request_before again."}
	request := core.Request{
		Receipt: core.Receipt{RequestID: id, WorkerID: "worker_limited", ContextLoss: loss},
		Status:  "completed", Reply: "Partial result.", StepLimit: limit,
	}
	record, err := json.Marshal(map[string]any{"worker": core.Worker{ID: request.WorkerID, Role: "read-only"}, "request": request})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, id+".json"), record, 0600); err != nil {
		t.Fatal(err)
	}
	service, err := core.NewService(t.Context(), state, "", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := serverFor(service, coordinator).Handler
	client := clientForDirectory(state, coordinator)
	client.http.Transport = autostartProbe(func(req *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response.Result(), nil
	})

	waited, err := client.WaitReply(t.Context(), id, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	read, err := client.ReadReply(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for name, result := range map[string]WaitReplyResult{"wait": waited, "read": read} {
		if result.StepLimit == nil || *result.StepLimit != *limit || result.ContextLoss == nil || *result.ContextLoss != *loss {
			t.Errorf("%s: step_limit %+v, context_loss %+v; want both", name, result.StepLimit, result.ContextLoss)
		}
	}
}

func TestTextLookupCountsOnlyPendingDecisionsAndOmitsTheirDetails(t *testing.T) {
	status := core.RequestStatus{Request: core.Request{
		Status:    "working",
		Questions: []core.Question{{ID: "previous", State: "answered"}, {ID: "current", State: "pending"}},
		Approvals: []core.Approval{{ID: "denied", State: "denied"}, {ID: "waiting", State: "pending"}},
	}}
	want := WaitReplyResult{Status: "working", PendingApproval: true, PendingQuestion: true}
	if got := textReply(status); got != want {
		t.Errorf("pending: %+v", got)
	}
	status.Questions[1].State = "answered"
	status.Approvals[1].State = "denied"
	if got := textReply(status); got != (WaitReplyResult{Status: "working"}) {
		t.Errorf("settled: %+v", got)
	}
}
