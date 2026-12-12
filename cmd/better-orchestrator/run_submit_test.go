package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestSubmitRunTargetsTheLabelAndExcludesAWorker(t *testing.T) {
	input, err := parseSubmitArgs([]string{"--run", "Release audit", "--task", "Follow up.", "--submission-id", "retry"})
	if err != nil || input.RunLabel != "Release audit" || input.WorkerID != "" || input.Task != "Follow up." || input.SubmissionID != "retry" {
		t.Fatalf("run submit input = %+v, %v", input, err)
	}
	for _, args := range [][]string{
		{"--run", "Release audit", "--worker", "worker_one", "--task", "Follow up."},
		{"worker_one", "--run", "Release audit", "--task", "Follow up."},
	} {
		if _, err := parseSubmitArgs(args); err == nil || !strings.Contains(err.Error(), "exclude each other") {
			t.Errorf("parseSubmitArgs(%v) returned %v, want mutually exclusive targets", args, err)
		}
	}
}

func TestSubmitRunPrintsAllEntriesAndSignalsARefusal(t *testing.T) {
	result := core.RunSubmitResult{RunLabel: "Release audit", ClosedWorkers: 1, Entries: []core.RunSubmitEntry{
		{WorkerID: "worker_refused", Error: "worker worktree was removed"},
		{WorkerID: "worker_open", Receipt: &core.Receipt{WorkerID: "worker_open", RequestID: "request_new", Runtime: core.RuntimeCodex}},
	}}
	var output bytes.Buffer
	if err := writeRunSubmitResult(&output, result, nil); err == nil {
		t.Fatal("run submit reported success for a partial refusal")
	}
	var printed core.RunSubmitResult
	if err := json.Unmarshal(output.Bytes(), &printed); err != nil || len(printed.Entries) != 2 ||
		printed.Entries[0].Error != "worker worktree was removed" || printed.Entries[1].Receipt == nil {
		t.Fatalf("printed run result = %s, error = %v", output.String(), err)
	}
}
