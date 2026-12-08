package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClaudeHooksReachTheTerminalWithoutAServiceAndJoinTheMatchingSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	root, err := os.MkdirTemp("/tmp", "bo-native-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	repo := filepath.Join(root, "checkout")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	const claudeID = "native-claude-integration"
	state := filepath.Join(root, "state")
	h := &harness{
		t: t, context: ctx, binary: suiteBinary, repo: repo, stateDir: state,
		env: append(os.Environ(), "BETTER_ORCHESTRATOR_STATE_DIR="+state,
			"CLAUDE_CODE_SESSION_ID="+claudeID, "BETTER_ORCHESTRATOR_SESSION="),
	}

	terminal := openTerminal(h)
	terminal.expect(ctx, t, "No running sessions yet")
	event := map[string]any{
		"session_id": claudeID, "cwd": repo, "agent_id": "native-explore",
		"agent_type": "Explore", "hook_event_name": "SubagentStart",
	}
	runTerminalClaudeHook(h, event)
	terminal.expect(ctx, t, "Claude · checkout")
	terminal.expect(ctx, t, "Claude subagents")
	terminal.expect(ctx, t, "Type · Explore")
	if sessions := listedSessions(h); len(sessions) != 0 {
		t.Fatalf("the hook started a service: %+v", sessions)
	}

	event["hook_event_name"] = "SubagentStop"
	event["last_assistant_message"] = "The checkout has five files."
	runTerminalClaudeHook(h, event)
	terminal.expect(ctx, t, "finished")
	terminal.expect(ctx, t, "The checkout has five files.")

	session := connectSession(h, "Live MCP session")
	terminal.expect(ctx, t, "Live MCP session")
	offset := len(terminal.contents())
	event["hook_event_name"] = "SubagentStart"
	runTerminalClaudeHook(h, event)
	terminal.expectAfter(ctx, t, offset, "running")

	offset = len(terminal.contents())
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	terminal.expectAfter(ctx, t, offset, "Claude · checkout")
}

func runTerminalClaudeHook(h *harness, event map[string]any) {
	h.t.Helper()
	payload, err := json.Marshal(event)
	if err != nil {
		h.t.Fatal(err)
	}

	command := h.command("hook", "claude")
	command.Stdin = bytes.NewReader(payload)
	if output, err := command.CombinedOutput(); err != nil || len(output) != 0 {
		h.t.Fatalf("hook returned %v with output %q", err, output)
	}
}
