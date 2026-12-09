package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestWaitAcceptsRequestReplyAndAny(t *testing.T) {
	for _, test := range []struct {
		args      []string
		requestID string
		options   waitOptions
	}{
		{[]string{"REQ", "--reply"}, "REQ", waitOptions{replyOnly: true}},
		{[]string{"--any"}, "", waitOptions{anyResult: true}},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			requestID, options, err := parseWaitArgs(test.args)
			if err != nil || requestID != test.requestID || options != test.options {
				t.Errorf("wait %v parsed as request %q, options %+v, error %v", test.args, requestID, options, err)
			}
		})
	}
}

func TestChangesAcceptsRequestThenPatchFlag(t *testing.T) {
	requestID, patch, err := parseChangesArgs([]string{"R1", "--patch"})
	if err != nil || requestID != "R1" || !patch {
		t.Errorf("changes R1 --patch parsed as request %q, patch %t, error %v", requestID, patch, err)
	}
}

func TestSubmitAcceptsNoReviewFlag(t *testing.T) {
	var input core.SubmitInput
	err := submitFlags(&input).Parse([]string{"--profile", "reviewed", "--no-review"})
	if err != nil {
		t.Fatal(err)
	}

	data, err := json.Marshal(input)
	if err != nil || !strings.Contains(string(data), `"no_review":true`) {
		t.Fatalf("submit input = %s, %v, want explicit review opt-out", data, err)
	}
}

func TestWaitAndChangesRejectInvalidArgumentsWithOneUsageLine(t *testing.T) {
	for _, args := range [][]string{
		{"wait", "--reply", "REQ"},
		{"wait", "R1", "R2"},
		{"wait", "R1", "--any"},
		{"wait", "R1", "--bogus"},
		{"wait", "R1", "--timeout", "-1"},
		{"wait", "R1", "--timeout", "9223372036"},
		{"wait", "--any", "--timeout", "5"},
		{"changes", "R1", "--patch", "extra"},
		{"changes", "R1", "--bogus"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, stderr, status := runTestCLI(t, args...)
			want := "usage: better-orchestrator " + strings.Join(commandPages[args[0]].usage, " | ") + "\n"
			if status == 0 || stdout != "" || stderr != want {
				t.Errorf("%v exited %d, stdout = %q, stderr = %q, want stderr %q", args, status, stdout, stderr, want)
			}
		})
	}
}
