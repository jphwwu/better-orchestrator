package opencode

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// observeFinished reports a finished shell call to the turn and returns the
// update the adapter sends to the request history.
func observeFinished(t *testing.T, f *acpFixture, id, status string, output map[string]any) runtime.ToolUpdate {
	t.Helper()
	var updates []runtime.ToolUpdate
	f.turn.tool = func(update runtime.ToolUpdate) { updates = append(updates, update) }

	call := map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": id, "title": "make", "name": "shell", "kind": "execute",
		"status": status, "rawInput": map[string]any{"command": "make", "workdir": f.checkout}, "rawOutput": output,
	}
	data, err := json.Marshal(map[string]any{"sessionId": "session-1", "update": call})
	if err != nil {
		t.Fatal(err)
	}
	f.turn.observe("session-1", data)

	if len(updates) == 0 {
		t.Fatalf("no update for %s", id)
	}
	return updates[len(updates)-1]
}

func TestOpenCodeUpdatesTellWhatBecameOfEachCommand(t *testing.T) {
	f := newACPFixture(t)
	f.turn.shellCalls["ran"] = approvalCall[shellInput]{}

	ran := observeFinished(t, f, "ran", "completed", map[string]any{"metadata": map[string]any{"exit": 0}})
	if ran.Status != "completed" || ran.Kind != "exec" || *ran.ExitCode != 0 || ran.Refusal != "" {
		t.Errorf("a command that ran: %+v", ran)
	}

	failed := observeFinished(t, f, "failed", "failed", map[string]any{"metadata": map[string]any{"exit": 2}})
	if failed.Status != "failed" || *failed.ExitCode != 2 {
		t.Errorf("a command that failed: %+v", failed)
	}

	// The user's denial: OpenCode fails the call and the approval of the
	// request records the decision.
	denied := observeFinished(t, f, "user", "failed", map[string]any{"error": "The user declined this tool call"})
	if denied.Status != "failed" || denied.ExitCode != nil || denied.Refusal != "" {
		t.Errorf("a command the user denied: %+v", denied)
	}
}

func TestOpenCodeShowsACommandTheBrokerRanWithItsExitCode(t *testing.T) {
	for _, test := range []struct {
		name, status string
		exit         int
	}{{"succeeded", "completed", 0}, {"failed", "failed", 3}} {
		t.Run(test.name, func(t *testing.T) {
			f := newACPFixture(t)
			// OpenCode shows the call it was denied as failed, whatever the broker's result was.
			f.turn.addHostResult("broker", "report", hostResult{output: "broker output", exit: test.exit})

			update := observeFinished(t, f, "broker", "failed", nil)
			if update.Status != test.status || *update.ExitCode != test.exit || *update.Output != "broker output" {
				t.Errorf("a brokered command: %+v", update)
			}
		})
	}
}

func TestOpenCodeRecordsTheBrokerResultOfAnApprovedGitCommand(t *testing.T) {
	f := newACPFixture(t)
	f.session.shellScope = &sandbox.Scope{Checkout: f.checkout, LookPath: exec.LookPath, Commits: true}
	// The fixture has no verified worktree, so the broker stops without a Git exit code.
	f.ask(t, 1, "execute", "shell", "git add .", map[string]any{"command": "git add .", "cwd": f.checkout})

	result, ok := f.turn.hostResult("call-1")
	if !ok || result.exit != 1 || !strings.Contains(result.output, "git add .") {
		t.Fatalf("broker result = %+v, %t", result, ok)
	}
	if len(f.turn.toolReports) != 1 {
		t.Errorf("the model was told %d times: %q", len(f.turn.toolReports), fmt.Sprint(f.turn.toolReports))
	}
}
