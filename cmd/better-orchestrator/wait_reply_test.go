package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

type replyAtDeadline struct {
	t      *testing.T
	result local.WaitReplyResult
}

func (fixture replyAtDeadline) WaitReply(ctx context.Context, requestID string, _ *time.Duration, ack string) (local.WaitReplyResult, error) {
	if requestID != "request_one" || ack != "stall_ack" {
		fixture.t.Fatalf("wait got request %q, ack %q", requestID, ack)
	}
	<-ctx.Done()
	return local.WaitReplyResult{}, ctx.Err()
}

func (fixture replyAtDeadline) ReadReply(ctx context.Context, requestID string) (local.WaitReplyResult, error) {
	if ctx.Err() != nil || requestID != "request_one" {
		fixture.t.Fatalf("fallback read got request %q, context error %v", requestID, ctx.Err())
	}
	return fixture.result, nil
}

func TestWaitReplyTimeoutFallbackPrintsTheSameFinishedResult(t *testing.T) {
	for _, test := range []struct {
		name      string
		result    local.WaitReplyResult
		wantReply string
		wantError string
	}{
		{"failed check", local.WaitReplyResult{
			Status: "completed", Reply: "Implemented.\n\n[Check failed: make test, exit 3\nbroken\n]",
		}, "Implemented.\n\n[Check failed: make test, exit 3\nbroken\n]", ""},
		{"canceled with WIP", local.WaitReplyResult{
			Status: "canceled", Reply: "Partial.", Incomplete: true,
			CanceledBy: &core.CancelSource{Source: core.CancelFromTUI, Action: "cancel"},
			WIPCommit:  "0123456789abcdef", Error: "Stopped.\nMore detail.",
		}, "Partial." + incompleteReplyMarker,
			"request canceled (canceled in the TUI); its reply is incomplete; WIP commit 0123456789ab saved the partial changes. Check the current worktree HEAD before continuing from this commit: Stopped."},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := waitForTextReply(t.Context(), replyAtDeadline{t: t, result: test.result}, "request_one",
				waitOptions{timeoutSeconds: 1, ack: "stall_ack"}, time.Nanosecond)
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			err = printReplyOrStall(&stdout, &stderr, "request_one", result)
			var message string
			if err != nil {
				message = err.Error()
			}
			if stdout.String() != test.wantReply || stderr.Len() != 0 || message != test.wantError {
				t.Fatalf("fallback = stdout %q, stderr %q, error %v", stdout.String(), stderr.String(), err)
			}
		})
	}
}

func TestWaitReplyPrintsThePartialReplyOfACanceledRequest(t *testing.T) {
	const warning = "unable to confirm termination of worker background terminals: operation not permitted"
	for _, tc := range []struct {
		name       string
		result     local.WaitReplyResult
		wantStderr []string
	}{
		{"canceled in the TUI", local.WaitReplyResult{Status: "canceled", Reply: "Partial review.", Error: warning + "\nmore detail", Incomplete: true,
			CanceledBy: &core.CancelSource{Source: core.CancelFromTUI, Action: "cancel"}},
			[]string{"request canceled", "canceled in the TUI", "incomplete", warning}},
		{"older service", local.WaitReplyResult{Status: "canceled", Reply: "Partial review."},
			[]string{"request canceled", "unknown source", "incomplete"}},
		{"interrupted", local.WaitReplyResult{Status: "interrupted", Reply: "Partial review.", Incomplete: true},
			[]string{"request interrupted", "incomplete"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			err := printReply(&stdout, tc.result)
			if err == nil {
				t.Fatal("an incomplete reply must end with a non-zero exit")
			}
			if !strings.HasPrefix(stdout.String(), "Partial review.") || !strings.Contains(stdout.String(), "Incomplete reply") {
				t.Fatalf("stdout = %q, want the partial reply marked incomplete", stdout.String())
			}
			for _, want := range tc.wantStderr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("stderr %q lacks %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "more detail") || strings.Contains(stdout.String(), warning) {
				t.Errorf("the warning must stay on one stderr line, apart from the reply: stdout %q, stderr %q", stdout.String(), err)
			}
		})
	}
}

func TestWaitReplyKeepsCompletedAndFailedRequestsAsBefore(t *testing.T) {
	var stdout bytes.Buffer
	if err := printReply(&stdout, local.WaitReplyResult{Status: "completed", Reply: "Done."}); err != nil || stdout.String() != "Done." {
		t.Fatalf("completed = %q, %v", stdout.String(), err)
	}

	stdout.Reset()
	err := printReply(&stdout, local.WaitReplyResult{Status: "failed", Reply: "Partial.", Error: "Intentional fixture failure."})
	if err == nil || stdout.Len() != 0 || !strings.Contains(err.Error(), "request failed: Intentional fixture failure.") {
		t.Fatalf("failed = stdout %q, error %v", stdout.String(), err)
	}

	stdout.Reset()
	err = printReply(&stdout, local.WaitReplyResult{Status: "failed", Error: "OpenCode stopped the request after a denied operation: x",
		WIPCommit: "0123456789abcdef0123"})
	if err == nil || !strings.Contains(err.Error(), "denied operation: x; WIP commit 0123456789ab saved the partial changes") {
		t.Fatalf("failed writer with a WIP commit = %v, want the commit named", err)
	}

	stdout.Reset()
	err = printReply(&stdout, local.WaitReplyResult{Status: "canceled"})
	if err == nil || stdout.Len() != 0 || err.Error() != "request canceled without a reply" {
		t.Fatalf("canceled without reply = stdout %q, error %v", stdout.String(), err)
	}
}

func TestReplyReportsRunningRequestWithoutPrintingItsDraft(t *testing.T) {
	var stdout bytes.Buffer
	err := printReply(&stdout, local.WaitReplyResult{Status: "working", Reply: "Draft reply."})
	if err == nil || !strings.Contains(err.Error(), "still running") || stdout.Len() != 0 {
		t.Fatalf("running reply = stdout %q, error %v", stdout.String(), err)
	}
}

// wait --reply and reply print the step limit and a context loss on stderr,
// beside the reply on stdout.
func TestWaitReplyNamesTheStepLimitAndTheContextLossOnStderr(t *testing.T) {
	result := local.WaitReplyResult{Status: "completed", Reply: "Partial result.",
		StepLimit:   &core.StepLimit{MaxSteps: 3, Outcome: core.StepLimitAsked, Note: "The worker was asked once."},
		ContextLoss: &core.ContextLoss{ResendRequestID: "request_before", Notice: "Send request_before again."}}
	var stdout, stderr bytes.Buffer

	if err := printReplyOrStall(&stdout, &stderr, "request_one", result); err != nil {
		t.Fatal(err)
	}

	if stdout.String() != "Partial result." {
		t.Fatalf("stdout = %q, want the reply alone", stdout.String())
	}
	for _, want := range []string{"step limit of 3 steps", "asked", "The worker was asked once.", "Send request_before again."} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr %q lacks %q", stderr.String(), want)
		}
	}
}

func TestTextReplyExplainsPendingApproval(t *testing.T) {
	for _, question := range []bool{false, true} {
		result := local.WaitReplyResult{Status: "working", PendingApproval: true, PendingQuestion: question}
		var stdout, stderr bytes.Buffer
		err := printTextReply(&stdout, &stderr, "request_one", result)
		if err == nil || !strings.Contains(err.Error(), "approval") || !strings.Contains(err.Error(), "TUI") || !strings.Contains(err.Error(), "request_one") || !strings.Contains(err.Error(), "oldest") || strings.Contains(err.Error(), "answer") != question || stdout.Len() != 0 {
			t.Errorf("pending question %t: %q, %v", question, stdout.String(), err)
		}
	}
}
