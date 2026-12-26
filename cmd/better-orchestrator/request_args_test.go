package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestWaitAcceptsRequestReplyAndAny(t *testing.T) {
	for _, test := range []struct {
		args       []string
		requestIDs []string
		options    waitOptions
	}{
		{[]string{"REQ", "--reply"}, []string{"REQ"}, waitOptions{replyOnly: true}},
		{[]string{"--any"}, nil, waitOptions{anyResult: true, debounceSeconds: 20}},
		{[]string{"--any", "--debounce", "0"}, nil, waitOptions{anyResult: true}},
		{[]string{"--run", "run-a"}, nil, waitOptions{runLabel: "run-a", debounceSeconds: 20}},
		{[]string{"--run", "run-a", "--until-quiescent"}, nil, waitOptions{runLabel: "run-a", untilQuiescent: true, debounceSeconds: 20, timeoutSeconds: 1800}},
		{[]string{"--run", "run-a", "--until-quiescent", "--timeout", "0", "--ack", "B1"}, nil, waitOptions{runLabel: "run-a", untilQuiescent: true, debounceSeconds: 20, ack: "B1"}},
		{[]string{"--run", "run-a", "--timeout", "60", "--debounce", "5"}, nil, waitOptions{runLabel: "run-a", debounceSeconds: 5, timeoutSeconds: 60}},
		{[]string{"R1", "R2"}, []string{"R1", "R2"}, waitOptions{}},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			requestIDs, options, err := parseWaitArgs(test.args)
			if err != nil || !slices.Equal(requestIDs, test.requestIDs) || options != test.options {
				t.Errorf("wait %v parsed as requests %q, options %+v, error %v", test.args, requestIDs, options, err)
			}
		})
	}
}

func TestStatusAndWaitAcceptFullForTheWholeTask(t *testing.T) {
	flags, toolGroups, full := statusFlags()
	if err := flags.Parse([]string{"--full"}); err != nil || *toolGroups || !*full {
		t.Errorf("status --full parsed with tool groups %t, full %t, error %v", *toolGroups, *full, err)
	}

	for _, args := range [][]string{{"R1", "--full"}, {"--any", "--full"}} {
		_, options, err := parseWaitArgs(args)
		if err != nil || !options.fullTask {
			t.Errorf("wait %v parsed as %+v, error %v", args, options, err)
		}
	}

	if _, _, err := parseWaitArgs([]string{"R1", "--reply", "--full"}); err == nil {
		t.Error("wait --reply --full was accepted; --reply prints no task")
	}
}

func TestWaitBriefRequiresARun(t *testing.T) {
	if _, _, err := parseWaitArgs([]string{"--run", "night", "--brief"}); err != nil {
		t.Errorf("wait --run night --brief: %v", err)
	}
	for _, args := range [][]string{{"--any", "--brief"}, {"REQUEST", "--brief"}} {
		if _, _, err := parseWaitArgs(args); err == nil {
			t.Errorf("wait %v accepted --brief without --run", args)
		}
	}
}

func TestWaitStallOverridesTheLimitForOneWait(t *testing.T) {
	for text, want := range map[string]time.Duration{"90s": 90 * time.Second, "0": 0} {
		requestIDs, options, err := parseWaitArgs([]string{"R1", "R2", "--stall", text})
		if err != nil || len(requestIDs) != 2 || options.stall == nil || *options.stall != want {
			t.Errorf("wait R1 R2 --stall %s parsed as %v, %+v, %v", text, requestIDs, options, err)
		}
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
		{"wait", "R1", "--stall", "-1s"},
		{"wait", "--any", "--stall", "5m"},
		{"wait", "R1", "--any"},
		{"wait", "R1", "--bogus"},
		{"wait", "R1", "--timeout", "-1"},
		{"wait", "R1", "--timeout", "9223372036"},
		{"wait", "--any", "--timeout", "5"},
		{"wait", "--until-quiescent"},
		{"wait", "--any", "--until-quiescent"},
		{"wait", "--run", "run-a", "R1"},
		{"wait", "--run", "run-a", "--any"},
		{"wait", "--run", "run-a", "--reply"},
		{"wait", "--run", "run-a", "--stall", "5m"},
		{"wait", "--run", "run-a", "--tool-groups"},
		{"wait", "--run", ""},
		{"wait", "--run", "run-a", "--debounce", "-1"},
		{"wait", "R1", "--debounce", "5"},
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

func TestWaitExplainsMultipleReplies(t *testing.T) {
	stdout, stderr, code := runTestCLI(t, "wait", "R1", "R2", "--reply")
	if stdout != "" || code != 1 || !strings.Contains(stderr, "exactly one request ID") || !strings.Contains(stderr, "wait ID1 --reply") || !strings.Contains(stderr, "wait ID1 ID2") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}
