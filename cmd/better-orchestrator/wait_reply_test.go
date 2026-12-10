package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestWaitReplyTimeoutFallbackKeepsTheWIPNote(t *testing.T) {
	result := replyFromStatus(core.CoordinatorRequest{Status: "canceled", Reply: "Partial.", Incomplete: true,
		WIPCommit: "0123456789abcdef", WIPMessage: "saved later"})
	if result.WIPCommit != "0123456789abcdef" || result.WIPMessage != "saved later" {
		t.Fatalf("reply from status = %+v, want the WIP commit and message", result)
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
