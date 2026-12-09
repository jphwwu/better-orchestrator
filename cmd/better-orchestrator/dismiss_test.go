package main

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestDismissReadsRequestFindingAndReason(t *testing.T) {
	input, err := parseDismissArgs([]string{"R1", "R2-1", "--reason", "A follow-up changed it."})
	want := core.DismissFindingInput{RequestID: "R1", FindingID: "R2-1", Reason: "A follow-up changed it."}
	if err != nil || input != want {
		t.Fatalf("dismiss parsed as %+v, %v", input, err)
	}
}

func TestDismissRejectsMissingArgumentsWithUsage(t *testing.T) {
	for _, args := range [][]string{
		{"dismiss", "R1", "--reason", "x"},
		{"dismiss", "R1", "F1"},
		{"dismiss", "R1", "F1", "--reason", " "},
		{"dismiss", "R1", "F1", "--reason", "x", "extra"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, stderr, status := runTestCLI(t, args...)
			want := "usage: better-orchestrator " + strings.Join(commandPages["dismiss"].usage, " | ") + "\n"
			if status == 0 || stdout != "" || stderr != want {
				t.Errorf("%v exited %d, stdout = %q, stderr = %q", args, status, stdout, stderr)
			}
		})
	}
}
