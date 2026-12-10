package opencode

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// How a call of the batch was answered, as the step of an interrupted
// sibling names it.
const (
	denialDeclined    = "was declined"
	denialRefused     = "was refused"
	denialHostSandbox = "ran in the host sandbox"
	denialGitBroker   = "ran in the Git broker"
)

// interruptedText is what OpenCode reports for a call it ended because a
// sibling call of the same batch was declined.
const interruptedText = "Tool execution interrupted"

// unknownInterruption is the step text of an interruption whose cause the
// service has no evidence for.
const unknownInterruption = "Interrupted by the runtime, reason not reported"

// batchDenial is a call Better Orchestrator answered to OpenCode with a
// denial: OpenCode treats that as a declined call and interrupts the other
// calls of the batch.
type batchDenial struct {
	toolID  string
	command string
	how     string
	// subject names the operation for the error of a stopped turn, reason
	// says why it was denied.
	subject string
	reason  string
}

// denied records that the service denied a shell command to OpenCode, how it
// handled it and why. A denial counts for interruptions reported after it,
// and the last one of the turn names the cause of a stop (denialSummary).
func (turn *turnUpdates) denied(toolID, command, how, reason string) {
	turn.record(batchDenial{toolID: toolID, command: command, how: how, subject: fmt.Sprintf("command %q", command), reason: reason})
}

// deniedTool records the denial of any other tool call: an edit, a web
// fetch, or a call whose permission request could not be matched. target
// is the operation as the interruption of a sibling names it.
func (turn *turnUpdates) deniedTool(tool toolCall, target, how, reason string) {
	turn.record(batchDenial{toolID: tool.ID, command: target, how: how, subject: toolSubject(tool, target), reason: reason})
}

func (turn *turnUpdates) record(denial batchDenial) {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	turn.denials = append(turn.denials, denial)
	turn.lastDenial = &denial
	turn.denialCount++
}

// toolSubject names a tool call: the tool and, when the call names one, the
// path or URL it works on.
func toolSubject(tool toolCall, target string) string {
	name := tool.Name
	if name == "" {
		name = tool.Kind
	}
	subject := "a tool call"
	if name != "" {
		subject = fmt.Sprintf("tool %q", name)
	}
	var input map[string]any
	_ = json.Unmarshal(tool.RawInput, &input)
	for _, key := range []string{"filePath", "file_path", "path", "url"} {
		if path, ok := input[key].(string); ok && path != "" {
			target = path
			break
		}
	}
	if target != "" {
		subject += " on " + target
	}

	return subject
}

// denialSummary names the last operation Better Orchestrator denied in this
// turn and why, with how many were denied, or returns "" when none was. It
// does not end with a batch: the turn's stop can follow any of them.
func (turn *turnUpdates) denialSummary() string {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	if turn.lastDenial == nil {
		return ""
	}

	summary := turn.lastDenial.subject + ": " + turn.lastDenial.reason
	if turn.denialCount > 1 {
		summary += fmt.Sprintf("; %d operations were denied in this request, this was the last", turn.denialCount)
	}

	return summary
}

// stopError is the error of a turn OpenCode stopped with stop reason
// cancelled without a cancel from Better Orchestrator.
func (turn *turnUpdates) stopError() error {
	if summary := turn.denialSummary(); summary != "" {
		return fmt.Errorf("OpenCode stopped the request after a denied operation: %s", summary)
	}

	return errors.New("OpenCode stopped the request (stop reason cancelled) although Better Orchestrator did not cancel it " +
		"and denied no operation; OpenCode's own permission rules may have denied one")
}

// mismatchReason says why a permission request does not belong to the call
// OpenCode displayed, or returns "" when it does. what names the kind of
// call ("command", "web fetch").
func mismatchReason[Input comparable](
	valid bool, tool toolCall, call approvalCall[Input], found bool, input Input, allow, deny, what string,
) string {
	switch {
	case !valid:
		return "its permission request was not a valid " + what
	case tool.Status != "pending" || !found || call.closed || call.callbackID != "" || call.automatic || call.input != input:
		return "its permission request did not match the " + what + " OpenCode had shown"
	case allow == "" || deny == "":
		return "its permission request did not offer one allow-once and one reject-once option"
	}

	return ""
}

// endBatch forgets the denials once the model goes on: the calls of a later
// batch are not interrupted because of them.
func (turn *turnUpdates) endBatch() {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	turn.denials = nil
}

// explainInterruption replaces OpenCode's bare "Tool execution interrupted"
// of a call with its cause, when the service denied another call of the
// batch before, and says that the cause is unknown otherwise.
func (turn *turnUpdates) explainInterruption(toolID string, output *string) *string {
	if !strings.Contains(*output, interruptedText) {
		return output
	}

	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	text := unknownInterruption
	for _, denial := range turn.denials {
		if denial.toolID != toolID {
			text = "Interrupted after " + `"` + denial.command + `"` + " in the same batch " + denial.how + " (step " + denial.toolID + ")"
			break
		}
	}
	return &text
}
