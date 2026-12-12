package integration

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const (
	stepFailuresTask = "Return the result after several failed steps"
	stepFailureCount = 18
)

type stepFailureResponse struct {
	StepSummary struct {
		Failed   int `json:"failed_steps"`
		Ordinary int `json:"ordinary_failed_steps"`
		Sandbox  int `json:"sandbox_failures"`
		Failures []struct {
			Command string `json:"command"`
			Code    *int   `json:"exit_code"`
			Reason  string `json:"reason"`
			Likely  bool   `json:"likely_sandbox"`
		} `json:"failures"`
		Omitted int `json:"failures_omitted"`
	} `json:"step_summary"`
}

func TestFailedStepsInCoordinatorStatusAndWaits(t *testing.T) {
	h := inClaudeConversation(newSessionFixture(t), deliveryOwnerSession)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--run", "night", "--task", stepFailuresTask)
	session := connectMCP(h)
	input := map[string]any{"run_label": "night", "until_quiescent": true, "debounce_seconds": 0}
	type bundleResponse struct {
		Entries []stepFailureResponse `json:"entries"`
	}
	check := func(t *testing.T, response stepFailureResponse, limit int) {
		t.Helper()
		summary := response.StepSummary
		if summary.Failed != stepFailureCount || summary.Ordinary != stepFailureCount-1 || summary.Sandbox != 1 ||
			len(summary.Failures) != limit || summary.Omitted != stepFailureCount-limit {
			t.Fatalf("failure counts = %+v", summary)
		}
		ordinary, sandbox := summary.Failures[0], summary.Failures[1]
		if ordinary.Command != "make test" || ordinary.Code == nil || *ordinary.Code != 2 ||
			ordinary.Reason != "assertion failed" || ordinary.Likely {
			t.Errorf("ordinary failure = %+v", ordinary)
		}
		if sandbox.Command != "gh issue list" || sandbox.Code == nil || *sandbox.Code != 1 ||
			sandbox.Reason != "error connecting to api.github.com" || !sandbox.Likely {
			t.Errorf("likely sandbox failure = %+v", sandbox)
		}
	}
	t.Run("run bundle", func(t *testing.T) {
		bundle := mcpJSON[bundleResponse](h, session, "wait_for_run", input)
		if len(bundle.Entries) != 1 {
			t.Fatalf("run entries = %+v", bundle.Entries)
		}
		check(t, bundle.Entries[0], 3)
		output, err := waitRun(h, "night", "--until-quiescent")
		if err != nil {
			t.Fatalf("wait --run: %v\n%s", err, output)
		}
		if len(output) >= core.RunBundleBudget {
			t.Fatalf("CLI run bundle has %d bytes", len(output))
		}
		_, payload, _ := strings.Cut(output, "\n")
		var cliBundle bundleResponse
		if err := json.Unmarshal([]byte(payload), &cliBundle); err != nil || len(cliBundle.Entries) != 1 {
			t.Fatalf("CLI run bundle = %s, %v", output, err)
		}
		check(t, cliBundle.Entries[0], 3)
	})
	t.Run("status and waits", func(t *testing.T) {
		args := map[string]any{"request_id": receipt.RequestID}
		check(t, cliJSON[stepFailureResponse](h, "status", receipt.RequestID), stepFailureCount)
		check(t, cliJSON[stepFailureResponse](h, "wait", receipt.RequestID), stepFailureCount)
		check(t, mcpJSON[stepFailureResponse](h, session, "request_status", args), stepFailureCount)
		check(t, mcpJSON[stepFailureResponse](h, session, "wait_for_reply", args), stepFailureCount)
	})
}

func stepFailureFixture(i int) (command, output string, exit int) {
	switch i {
	case 0:
		return "make\ntest", "\nassertion failed\nextra detail", 2
	case 1:
		return "gh issue list", "error connecting to api.github.com\nCheck your internet connection", 1
	default:
		return fmt.Sprintf("make test-%d %s", i, strings.Repeat("<", 300)), strings.Repeat("<", 500), 2
	}
}
