package claudecode

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// outcomeUpdate asks the stream for the permission of one Bash command and
// returns the update the adapter sends when the tool result arrives.
func outcomeUpdate(t *testing.T, command string, observer *runtime.ApprovalObserver, isError bool) runtime.ToolUpdate {
	t.Helper()
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	launch := launcher{checkout: checkout, scope: &sandbox.Scope{Checkout: checkout, Commits: true, LookPath: exec.LookPath}}
	stream, reply, err := newControlStream(t.Context(), &exec.Cmd{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.close()
	defer reply.Close()

	input, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	request := controlRequest{ToolName: "Bash", ToolUseID: "toolu_1", Input: input}
	go func() {
		// Drain the stream's answers, which the test does not inspect.
		_ = json.NewDecoder(reply).Decode(&struct{}{})
	}()
	if err := stream.requestPermission("1", request, launch, observer); err != nil {
		t.Fatal(err)
	}

	var updates []runtime.ToolUpdate
	turn := turnUpdates{
		id: "turn", tool: func(update runtime.ToolUpdate) { updates = append(updates, update) },
		approvals: observer, hostExit: stream.takeHostExit, refusal: stream.takeRefusal,
	}
	turn.finishTool(contentBlock{ToolUseID: "toolu_1", IsError: isError, Content: json.RawMessage(`"output"`)})

	return updates[len(updates)-1]
}

func TestClaudeCodeUpdatesTellWhatBecameOfEachCommand(t *testing.T) {
	ran := outcomeUpdate(t, "pwd", nil, false)
	if ran.Status != "completed" || ran.ExitCode != nil || ran.Refusal != "" {
		t.Errorf("a command that ran: %+v", ran)
	}

	failed := outcomeUpdate(t, "pwd", nil, true)
	if failed.Status != "failed" || failed.Refusal != "" {
		t.Errorf("a command that failed: %+v", failed)
	}

	// Without approvals the command is refused and the update says why.
	refused := outcomeUpdate(t, "curl https://example.com", nil, true)
	if refused.Status != "failed" || refused.Refusal != runtime.ApprovalsDisabled {
		t.Errorf("a command refused by policy: %+v", refused)
	}

	// The user denies it: the approval records the decision, the update has no reason of its own.
	observer := &runtime.ApprovalObserver{Pending: func(_ string, _ runtime.Operation, answer func(runtime.Decision) error) {
		_ = answer(runtime.Deny)
	}}
	denied := outcomeUpdate(t, "curl https://example.com", observer, true)
	if denied.Status != "failed" || denied.Refusal != "" {
		t.Errorf("a command the user denied: %+v", denied)
	}
}

// The broker ran the command, but its result could not be shown (the fixture
// has no report directory): the update carries the broker's exit code.
func TestClaudeCodeShowsABrokeredCommitWithItsExitCode(t *testing.T) {
	update := outcomeUpdate(t, "git add .", nil, true)
	if update.Status != "failed" || update.ExitCode == nil || *update.ExitCode != 1 || update.Refusal != "" {
		t.Errorf("a brokered command: %+v", update)
	}
}
