package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestWaitReplyOnAStalledRequestPrintsOneLineAndExitsWithTheStallCode(t *testing.T) {
	since := time.Date(2026, 12, 10, 14, 5, 0, 0, time.Local)
	result := local.WaitReplyResult{Status: "working", Stalled: &core.Stall{Since: since, Seconds: 750, LimitSeconds: 600}, AckID: "stall_ack"}

	var stdout, stderr bytes.Buffer
	err := printReplyOrStall(&stdout, &stderr, "request_42", result)
	if !errors.Is(err, errStalled) {
		t.Fatalf("error = %v, want the stall exit", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("a stalled wait printed a reply: %q", stdout.String())
	}

	line := strings.TrimSuffix(stderr.String(), "\n")
	if strings.Contains(line, "\n") {
		t.Fatalf("message has several lines: %q", stderr.String())
	}
	for _, want := range []string{"request_42", "stalled", "since 14:05", "12 min", "limit 10 min", "wait again", "cancel", "follow-up", "restart", "--ack stall_ack"} {
		if !strings.Contains(line, want) {
			t.Errorf("message %q lacks %q", line, want)
		}
	}
}

func TestWaitReplyPrintsAFinishedReplyEvenWithAStallLeftOver(t *testing.T) {
	var stdout, stderr bytes.Buffer
	result := local.WaitReplyResult{Status: "completed", Reply: "Done.", Stalled: &core.Stall{Seconds: 750, LimitSeconds: 600}}
	if err := printReplyOrStall(&stdout, &stderr, "request_42", result); err != nil || stdout.String() != "Done." || stderr.Len() != 0 {
		t.Fatalf("finished reply = stdout %q, stderr %q, error %v", stdout.String(), stderr.String(), err)
	}
}

func TestWaitAcceptsStallTogetherWithReply(t *testing.T) {
	requestIDs, options, err := parseWaitArgs([]string{"REQ", "--reply", "--stall", "5m"})
	if err != nil || len(requestIDs) != 1 || !options.replyOnly || options.stall == nil || *options.stall != 5*time.Minute {
		t.Fatalf("wait REQ --reply --stall 5m parsed as %v, %+v, %v", requestIDs, options, err)
	}
}
