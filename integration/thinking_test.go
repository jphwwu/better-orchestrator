package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	thinkingTask       = "Walk through the two checks."
	thinkingFirstLine  = "Consider the existing behavior."
	thinkingLatestLine = "Compare the second result."
	thinkingReply      = "Both checks finished."
	nextThinkingChunk  = "next-thinking-chunk"
	finishThinkingTurn = "finish-thinking-turn"
)

func TestRuntimeThinkingAppearsInTheTUIOnly(t *testing.T) {
	for _, runtimeName := range []string{"codex", "opencode", "claude-code"} {
		t.Run(runtimeName, func(t *testing.T) {
			if runtimeName != "codex" && runtime.GOOS != "darwin" {
				t.Skip("requires the macOS sandbox")
			}

			var h *harness
			switch runtimeName {
			case "opencode":
				h = newOpenCodeFixture(t)
			case "claude-code":
				configureThinkingClaudeFixture(t)
				h = newSessionFixture(t)
			default:
				h = newSessionFixture(t)
			}
			useFlatWorkerList(h)
			receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", runtimeName, "--task", thinkingTask)
			terminal := openTerminalAt(h, 35, 120)
			expectChunk := func(chunk string) {
				t.Helper()
				if runtimeName == "codex" {
					terminal.expectScreen(t, 35, 120, "single live reasoning summary", func(screen string) bool {
						return strings.Contains(screen, "▾ Reasoning summary") && strings.Count(screen, chunk) == 1
					})
				} else {
					terminal.expect(h.context, t, "▸ Thinking · "+chunk)
				}
			}
			expectChunk(thinkingFirstLine)
			releaseThinkingFixture(h, nextThinkingChunk)
			expectChunk(thinkingLatestLine)
			releaseThinkingFixture(h, finishThinkingTurn)

			mcp := connectMCP(h)
			params := map[string]any{"request_id": receipt.RequestID}
			for _, body := range []json.RawMessage{
				cliJSON[json.RawMessage](h, "wait", receipt.RequestID),
				cliJSON[json.RawMessage](h, "status", receipt.RequestID),
				mcpJSON[json.RawMessage](h, mcp, "request_status", params),
				mcpJSON[json.RawMessage](h, mcp, "wait_for_reply", params),
			} {
				var response testRequest
				if err := json.Unmarshal(body, &response); err != nil || response.Status != "completed" || response.Reply != thinkingReply {
					t.Fatalf("coordinator result = %s (%v)", body, err)
				}
				for _, hidden := range []string{thinkingFirstLine, thinkingLatestLine, `"thinking"`, "opaque-thinking-fixture"} {
					if strings.Contains(string(body), hidden) {
						t.Fatalf("coordinator result exposed %q: %s", hidden, body)
					}
				}
			}

			terminal.detach(h.context, t)
			h.crash()
			h.startService()
			terminal = openTerminalAt(h, 35, 120)
			terminal.expect(h.context, t, "▸ 2 steps")
			press := func(keys, expected string) {
				t.Helper()
				checkpoint := len(terminal.contents())
				terminal.typeKeys(t, keys)
				terminal.expectAfter(h.context, t, checkpoint, expected)
			}

			if runtimeName == "codex" {
				terminal.expectScreen(t, 35, 120, "recorded provider summary", screenHas("▾ Reasoning summary", thinkingFirstLine, thinkingLatestLine))
				press("\x1b3", "▸ Reasoning summary")
			}
			press("\x0e\x0f", "▾ 2 steps")
			terminal.expect(h.context, t, "▸ Thinking ·")
			if strings.Contains(terminal.screen(35, 120), thinkingFirstLine) {
				t.Fatal("the chronological thinking item was expanded before opening it")
			}
			if runtimeName == "claude-code" {
				terminal.expect(h.context, t, "▸ Thinking (hidden by the provider)")
			}

			toolLabel := thinkingFixtureToolLabel(runtimeName)
			press("\x0e", "› ▸ "+toolLabel+" before-check")
			press("\x0e", "› ▸ Thinking ·")
			press("\x0f", thinkingFirstLine)
			terminal.expect(h.context, t, thinkingLatestLine)
			press("\x0e", "› ▸ "+toolLabel+" after-check")
		})
	}
}

func thinkingFixtureToolLabel(runtimeName string) string {
	switch runtimeName {
	case "codex":
		return "exec"
	case "claude-code":
		return "read Read"
	default:
		return "read"
	}
}

func releaseThinkingFixture(h *harness, name string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.repo, name), nil, 0600); err != nil {
		h.t.Fatal(err)
	}
}

func waitForThinkingFixture(name string) error {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
	return fmt.Errorf("thinking fixture did not receive %s", name)
}

func configureThinkingClaudeFixture(t *testing.T) {
	t.Helper()
	profile := t.TempDir()
	path := filepath.Join(profile, "claude")
	script := `#!/bin/sh
case "$1" in
--version) printf '%s\n' '2.1.339 (Claude Code)'; exit ;;
esac
if [ "$3" = auth ]; then
    printf '%s\n' '{"loggedIn":true,"apiProvider":"firstParty"}'
    exit
fi
for session do :; done
emit() { printf '{"session_id":"%s",%s\n' "$session" "$1"; }
partial() { emit "\"type\":\"stream_event\",\"event\":$1}"; }
emit '"type":"system","subtype":"init","permissionMode":"plan","tools":["Glob","Grep","Read"],"mcp_servers":[]}'
emit '"type":"assistant","message":{"id":"before","content":[{"type":"tool_use","id":"first","name":"Read","input":{"file_path":"before-check"}}]}}'
emit '"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"first","content":"read"}]}}'
partial '{"type":"message_start","message":{"id":"think"}}'
partial '{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}'
partial '{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"` + thinkingFirstLine + `"}}'
while [ ! -f ` + nextThinkingChunk + ` ]; do sleep 0.05; done
partial '{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"\n` + thinkingLatestLine + `"}}'
while [ ! -f ` + finishThinkingTurn + ` ]; do sleep 0.05; done
partial '{"type":"content_block_stop","index":0}'
emit '"type":"assistant","message":{"id":"think","content":[{"type":"thinking","thinking":"` + thinkingFirstLine + `\n` + thinkingLatestLine + `"}]}}'
partial '{"type":"message_stop"}'
emit '"type":"assistant","message":{"id":"after","content":[{"type":"tool_use","id":"second","name":"Read","input":{"file_path":"after-check"}}]}}'
emit '"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"second","content":"read"}]}}'
emit '"type":"assistant","message":{"id":"hidden","content":[{"type":"redacted_thinking","data":"opaque-thinking-fixture"}]}}'
emit '"type":"result","subtype":"success","result":"` + thinkingReply + `"}'
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", path)
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
}
