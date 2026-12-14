package copilot

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
)

// refusal is one operation the service refused during a turn.
type refusal struct{ operation, reason string }

// steps maps a turn's tool calls onto the request's steps. The Git tool
// reports from a goroutine of its own, before or after Copilot's update of
// the same call arrives.
type steps struct {
	mu    sync.Mutex
	calls map[string]*step
}

// step is one tool call. Copilot names its kind and its input only in the
// first update.
type step struct {
	kind, call string
	// settled is set once the service itself said what became of the call.
	// Copilot's later updates show a refusal or a failed Git command as a
	// plain failure.
	settled bool
}

// deniedCode is the code of a tool call that a permission or a rule of
// --deny-tool kept from running (measured).
const deniedCode = "denied"

// sandboxedEdit is what Copilot's edit tool reports for a file the sandbox
// does not let it write. It asks for no permission then (measured).
const sandboxedEdit = "Outside the sandbox's writable paths."

// toolResult is the rawOutput of a tool call that ended.
type toolResult struct {
	Message string `json:"message"`
	Code    string `json:"code"`
	// Contents holds the exit of a shell command.
	Contents []struct {
		Type      string `json:"type"`
		ExitCode  *int   `json:"exitCode"`
		Directory string `json:"cwd"`
	} `json:"contents"`
}

// shellExit is the exit code of a shell command and the directory its shell
// was in, which tells whether a test ran in the worktree.
func (r toolResult) shellExit() (code *int, directory string) {
	for _, content := range r.Contents {
		if content.Type == "shell_exit" {
			return content.ExitCode, content.Directory
		}
	}
	return nil, ""
}

// tool maps a tool call: pending until completed or failed, so a running
// tool pauses the silence clock.
func (t *turn) tool(update toolUpdate) {
	if update.ToolCallID == "" {
		return
	}
	kind, call := toolKind(update.Kind), update.Title
	if update.RawInput.Command != "" {
		call = update.RawInput.Command
	}
	if update.Title == gitToolTitle {
		kind = "exec"
	}
	if kind == "edit" && update.RawInput.Path != "" {
		// The title shortens the path.
		call = update.RawInput.Path
	}

	t.steps.mu.Lock()
	defer t.steps.mu.Unlock()
	known := t.steps.calls[update.ToolCallID]
	if known == nil {
		known = &step{kind: kind, call: call}
		t.steps.calls[update.ToolCallID] = known
	}
	if known.settled {
		return
	}

	var result toolResult
	_ = json.Unmarshal(update.RawOutput, &result)
	status := ""
	switch update.Status {
	case "pending", "in_progress":
		status = "running"
	case "completed", "failed":
		status = update.Status
	}
	if status == "failed" && result.Code == deniedCode {
		t.settle(update.ToolCallID, known.kind, known.call, declined(known.kind, t.session.ruleRefusal(*known, result.Message)))
		return
	}

	if status == "failed" && known.kind == "edit" && strings.HasPrefix(result.Message, sandboxedEdit) {
		reason := t.session.editRefusal(known.call)
		if reason == "" {
			reason = outsideRefusal
		}
		t.settle(update.ToolCallID, known.kind, known.call, declined(known.kind, reason))
		return
	}

	var output *string
	if text := toolText(update.Content); text != "" {
		output = &text
	} else if status == "failed" && result.Message != "" {
		output = &result.Message
	}
	activity := ""
	if call != "" && status == "running" {
		activity = "Running " + call
	}
	exitCode, directory := result.shellExit()
	t.observeTool(runtime.ToolUpdate{
		TurnID: t.id, ItemID: update.ToolCallID, Kind: kind, Call: call, Status: status, ExitCode: exitCode, Directory: directory,
		Output: output, Activity: activity,
	})
}

// ruleRefusal is the reason of a call that a rule of --deny-tool refused. No
// permission request reaches the service for it (measured).
func (s *Session) ruleRefusal(call step, message string) string {
	if reason := s.shellRefusal(call.call); call.kind == "exec" && reason != "" {
		return reason
	}
	return "Copilot CLI refused it: " + message
}

// decline records a call the service refused.
func (t *turn) decline(id, kind, call, reason string) {
	if id == "" {
		return
	}
	t.steps.mu.Lock()
	defer t.steps.mu.Unlock()
	t.settle(id, kind, call, declined(kind, reason))
}

// gitToolEnded records what became of a call of the Git tool.
func (t *turn) gitToolEnded(id, command string, outcome gitOutcome) {
	ended := declined("exec", outcome.refusal)
	if outcome.refusal == "" {
		ended = runtime.ToolUpdate{Status: "completed", ExitCode: &outcome.exitCode, Output: &outcome.report}
	}
	t.steps.mu.Lock()
	defer t.steps.mu.Unlock()
	t.settle(id, "exec", command, ended)
}

// declined is the end of a step that did not run. The request's status shows
// the reason of a command; of any other step it shows only the output.
func declined(kind, reason string) runtime.ToolUpdate {
	update := runtime.ToolUpdate{Status: "declined", Refusal: reason}
	if kind != "exec" {
		update.Output = &reason
	}
	return update
}

// settle reports the end of a call; t.steps.mu is held.
func (t *turn) settle(id, kind, call string, update runtime.ToolUpdate) {
	t.steps.calls[id] = &step{kind: kind, call: call, settled: true}
	update.TurnID, update.ItemID, update.Kind, update.Call = t.id, id, kind, call
	t.observeTool(update)
}

func (t *turn) observeTool(update runtime.ToolUpdate) {
	if t.req.ObserveTool != nil {
		update.Call = t.session.imported.redact(update.Call)
		update.Activity = t.session.imported.redact(update.Activity)
		update.Directory = t.session.imported.redact(update.Directory)
		update.Refusal = t.session.imported.redact(update.Refusal)
		update.Delta = t.session.imported.redact(update.Delta)
		if update.Output != nil {
			output := t.session.imported.redact(*update.Output)
			update.Output = &output
		}
		t.req.ObserveTool(update)
	}
}

// refusalNotes tell the coordinating agent what was not done and why, after
// the reply: Copilot's model learns no reason.
func (t *turn) refusalNotes() string {
	var notes strings.Builder
	for _, refused := range t.refused {
		fmt.Fprintf(&notes, "\nBetter Orchestrator refused %s: %s.", refused.operation, strings.TrimSuffix(refused.reason, "."))
	}
	if t.cut != nil {
		notes.WriteString("\nCopilot CLI ended the turn after the last refusal.")
	}
	return notes.String()
}

// gitRule tells a writer's model how to write in Git.
const gitRule = "Your commands run in a sandbox without network. They write in your worktree and in $TMPDIR, so run builds, tests and edits normally. " +
	"Git writes do not work in the shell: stage, commit and merge only with the tool " + gitToolTitle + ", with one Git command line as its command. " +
	"Call it alone in a step and wait for its result, because calls of one step run at the same time. " +
	"Copilot CLI shows a refused operation only as a permission that was denied. Do not repeat it or look for a way around it; " +
	"go on with what the sandbox allows and name it in your reply."
