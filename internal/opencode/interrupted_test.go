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

const unknownCause = "Interrupted by the runtime, reason not reported"

// recordTools makes the fixture keep the step updates the turn reports.
func (f *acpFixture) recordTools() *[]runtime.ToolUpdate {
	var updates []runtime.ToolUpdate
	f.turn.tool = func(update runtime.ToolUpdate) { updates = append(updates, update) }
	return &updates
}

// interrupt reports a sibling call the way OpenCode ends the other calls of
// a batch once one of them was declined.
func (f *acpFixture) interrupt(t *testing.T, id, command string) {
	t.Helper()
	update := map[string]any{
		"sessionUpdate": "tool_call_update", "toolCallId": id, "status": "failed", "title": "shell", "name": "shell",
		"kind": "execute", "rawInput": map[string]any{"command": command, "workdir": f.checkout},
		"content": []map[string]any{{"type": "content", "content": map[string]any{"type": "text", "text": "Tool execution interrupted"}}},
	}
	data, err := json.Marshal(update)
	if err != nil {
		t.Fatal(err)
	}
	f.handle(t, fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":%s}}`, data))
}

// finishedOutput is the output of the last failed update of the call.
func finishedOutput(t *testing.T, updates []runtime.ToolUpdate, id string) string {
	t.Helper()
	for i := len(updates) - 1; i >= 0; i-- {
		if updates[i].ItemID == id && updates[i].Status == "failed" && updates[i].Output != nil {
			return *updates[i].Output
		}
	}
	t.Fatalf("no failed update of %s in %+v", id, updates)
	return ""
}

func (f *acpFixture) withCommitScope() {
	f.session.shellScope = &sandbox.Scope{Checkout: f.checkout, LookPath: exec.LookPath, Commits: true}
}

func TestInterruptedSiblingNamesTheDeclinedCall(t *testing.T) {
	f := newACPFixture(t)
	updates := f.recordTools()
	f.withCommitScope()
	const declined = "git commit -C HEAD"
	f.ask(t, 1, "execute", "shell", declined, map[string]any{"command": declined, "cwd": f.checkout})

	f.interrupt(t, "call-2", "go test ./...")

	got := finishedOutput(t, *updates, "call-2")
	want := `Interrupted after "git commit -C HEAD" in the same batch was declined (step call-1)`
	if !strings.Contains(got, want) {
		t.Fatalf("output = %q, want it to contain %q", got, want)
	}
}

func TestInterruptedSiblingNamesTheCallRunInTheGitBroker(t *testing.T) {
	f := newACPFixture(t)
	updates := f.recordTools()
	f.withCommitScope()
	f.ask(t, 1, "execute", "shell", "git add file", map[string]any{"command": "git add file", "cwd": f.checkout})

	f.interrupt(t, "call-2", "go test ./...")

	got := finishedOutput(t, *updates, "call-2")
	if want := `Interrupted after "git add file" in the same batch ran in the Git broker (step call-1)`; !strings.Contains(got, want) {
		t.Fatalf("output = %q, want it to contain %q", got, want)
	}
}

func TestInterruptionWithoutAKnownCauseSaysSo(t *testing.T) {
	f := newACPFixture(t)
	updates := f.recordTools()

	f.interrupt(t, "call-2", "go test ./...")

	if got := finishedOutput(t, *updates, "call-2"); got != unknownCause {
		t.Fatalf("output = %q", got)
	}
}

func TestSiblingDeniedAfterTheInterruptionIsNotItsCause(t *testing.T) {
	f := newACPFixture(t)
	updates := f.recordTools()
	f.withCommitScope()

	f.interrupt(t, "call-2", "go test ./...")
	f.ask(t, 1, "execute", "shell", "git commit -C HEAD", map[string]any{"command": "git commit -C HEAD", "cwd": f.checkout})

	if got := finishedOutput(t, *updates, "call-2"); got != unknownCause {
		t.Fatalf("the later denial was named as the cause: %q", got)
	}
}

func TestDenialOfAnEarlierStepIsNotACauseInALaterOne(t *testing.T) {
	f := newACPFixture(t)
	updates := f.recordTools()
	f.withCommitScope()
	f.ask(t, 1, "execute", "shell", "git commit -C HEAD", map[string]any{"command": "git commit -C HEAD", "cwd": f.checkout})
	f.handle(t, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"next step"}}}}`)

	f.interrupt(t, "call-2", "go test ./...")

	if got := finishedOutput(t, *updates, "call-2"); got != unknownCause {
		t.Fatalf("output = %q", got)
	}
}
