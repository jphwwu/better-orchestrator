package opencode

import "strings"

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
}

// denied records that the service denied the call to OpenCode, and how it
// handled the command. A denial counts for interruptions reported after it.
func (turn *turnUpdates) denied(toolID, command, how string) {
	turn.reportMu.Lock()
	defer turn.reportMu.Unlock()
	turn.denials = append(turn.denials, batchDenial{toolID: toolID, command: command, how: how})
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
