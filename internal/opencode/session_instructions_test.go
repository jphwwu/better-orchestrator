package opencode

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestWritingWorkerWithoutBaseCommitGetsNoEditableInstructions(t *testing.T) {
	checkout := t.TempDir()
	writeInstructionFile(t, filepath.Join(checkout, "AGENTS.md"), "Worker-edited rules.")
	policy := WorkerPolicy{Checkout: checkout, SourceCheckout: t.TempDir()}

	text, note := startupInstructions(t.Context(), policy)

	if text != "" {
		t.Fatalf("instructions = %q, want none instead of the worker's editable copy", text)
	}
	if !strings.Contains(note, "AGENTS.md") {
		t.Fatalf("note = %q, want a visible note about the skipped instructions", note)
	}
}

func TestReadOnlyWorkerReadsTheCheckoutInstructions(t *testing.T) {
	checkout := t.TempDir()
	writeInstructionFile(t, filepath.Join(checkout, "AGENTS.md"), "Rules.")

	text, note := startupInstructions(t.Context(), WorkerPolicy{Checkout: checkout})

	if text != "Rules." || note != "" {
		t.Fatalf("startupInstructions = %q, %q; want the file and no note", text, note)
	}
}

func TestPromptPutsInstructionsBeforeHistoryUnderOneRequestMarker(t *testing.T) {
	session := &Session{instructions: "Rules.", history: "Earlier conversation.\n"}

	prompt := session.prompt("Do it.")

	if strings.Count(prompt, "New request:") != 1 {
		t.Fatalf("prompt has several request markers:\n%s", prompt)
	}
	rules, history, request := strings.Index(prompt, "Rules."), strings.Index(prompt, "Earlier conversation."), strings.Index(prompt, "Do it.")
	if !(rules < history && history < request) {
		t.Fatalf("prompt order is wrong:\n%s", prompt)
	}
}

func TestInstructionsStayUntilThePromptIsAccepted(t *testing.T) {
	session := &Session{instructions: "Rules.", history: "Earlier.\n"}

	first := session.prompt("One.")
	again := session.prompt("One.")
	if first != again {
		t.Fatalf("building the prompt consumed state:\n%s\n---\n%s", first, again)
	}

	session.promptAccepted()

	if next := session.prompt("Two."); strings.Contains(next, "Rules.") || strings.Contains(next, "Earlier.") {
		t.Fatalf("an accepted prompt must not repeat the instructions or history:\n%s", next)
	}
}

func TestInstructionsAreConsumedOnceOpenCodeAnswersThePrompt(t *testing.T) {
	var session *Session
	_, _, err := runScriptedPrompt(t, func(s *Session) {
		session = s
		s.instructions, s.history = "Rules.", "Earlier.\n"
	}, replyChunk, transportFailure)

	if err == nil {
		t.Fatal("the scripted prompt did not fail")
	}
	if session.instructions != "" || session.history != "" {
		t.Fatalf("OpenCode answered the prompt before it failed, so its session holds the instructions: %q, %q",
			session.instructions, session.history)
	}
}

func TestInstructionsStayWhenThePromptFailsBeforeOpenCodeAnswers(t *testing.T) {
	var session *Session
	_, _, err := runScriptedPrompt(t, func(s *Session) {
		session = s
		s.instructions, s.history = "Rules.", "Earlier.\n"
	}, retryNotice, retryCleared, transportFailure)

	if err == nil {
		t.Fatal("the scripted prompt did not fail")
	}
	if session.instructions != "Rules." || session.history != "Earlier.\n" {
		t.Fatalf("a prompt OpenCode never answered lost its instructions: %q, %q", session.instructions, session.history)
	}
}
