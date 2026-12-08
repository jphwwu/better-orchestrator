package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestClaudeCodeStartExplainsMissingCLI(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", "/nonexistent/claude")
	h := newSessionFixture(t)
	session := connectMCP(h)
	input := map[string]any{"runtime": "claude-code", "repository": h.repo, "task": "Review the repository.", "submission_id": "missing-claude-1"}

	receipt := mcpJSON[testReceipt](h, session, "start_worker", input)
	if receipt.Runtime != "claude-code" {
		t.Fatalf("MCP receipt runtime = %q, want claude-code: %+v", receipt.Runtime, receipt)
	}
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if result.Status != "failed" || !strings.Contains(result.Error, "Install Claude Code") {
		t.Fatalf("MCP missing runtime result = %+v", result)
	}

	cliReceipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo,
		"--task", "Review the repository.", "--submission-id", "missing-claude-1")
	if cliReceipt != receipt {
		t.Fatalf("CLI receipt = %+v, MCP receipt = %+v", cliReceipt, receipt)
	}
	if output, err := h.command("status", cliReceipt.RequestID).CombinedOutput(); err != nil || !strings.Contains(string(output), "Install Claude Code") {
		t.Fatalf("CLI missing runtime result = %v: %s", err, output)
	}
}

func TestClaudeCodeRejectsAnUnverifiedStart(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires the macOS sandbox")
	}

	for _, tc := range []struct {
		name    string
		version string
		want    string
	}{
		{name: "unsupported permissions", version: "2.1.331", want: "incompatible Claude Code version"},
		{name: "no login", version: "2.1.332", want: "claude auth login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := t.TempDir()
			fake := filepath.Join(profile, "claude")
			script := fmt.Sprintf(`#!/bin/sh
case "$1" in
--version) printf '%%s (Claude Code)\n' '%s' ;;
--restricted) printf '%%s\n' '{"loggedIn":false,"apiProvider":"firstParty"}'; exit 1 ;;
esac
`, tc.version)
			if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}

			t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", fake)
			t.Setenv("CLAUDE_CONFIG_DIR", profile)
			h := newSessionFixture(t)
			session := connectMCP(h)
			receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
				"runtime": "claude-code", "repository": h.repo, "task": "Review the repository.",
			})
			if receipt.Runtime != "claude-code" {
				t.Fatalf("rejected start runtime = %q, want claude-code: %+v", receipt.Runtime, receipt)
			}
			result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
			if result.Status != "failed" || !strings.Contains(result.Error, tc.want) {
				t.Fatalf("unverified Claude Code start = %+v, want %q", result, tc.want)
			}
			workers := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers
			if len(workers) != 0 {
				t.Fatalf("unverified Claude Code start left a worker: %+v", workers)
			}
		})
	}
}

type claudeMessage struct {
	Role    string
	Content []struct {
		Type      string
		Text      string
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
}

type claudeModelRequest struct {
	Model    string
	Messages []claudeMessage
	Tools    []struct{ Name string }
	System   json.RawMessage
}

type claudePacket map[string]any

func TestInstalledClaudeCodeReviewsWithAReadOnlyToolSurface(t *testing.T) {
	const readID = "toolu_fixture_read"
	const writeID = "toolu_fixture_write"
	var replies atomic.Int32
	var repository atomic.Value
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		var tools []string
		for _, tool := range request.Tools {
			tools = append(tools, tool.Name)
		}

		want := map[string]bool{"Read": true, "Glob": true, "Grep": true}
		seen := make(map[string]bool)
		for _, name := range tools {
			seen[name] = true
		}

		if !reflect.DeepEqual(seen, want) {
			t.Errorf("provider tools = %v, want Read, Glob and Grep", tools)
		}

		number := replies.Add(1)
		if number == 1 {
			expectReadOnlyCharter(t, string(request.System), repository.Load().(string))
			claudeSSE(w, request.Model, number, "tool_use",
				claudePacket{"type": "tool_use", "id": readID, "name": "Read", "input": claudePacket{"file_path": "example.txt"}},
				claudePacket{"type": "tool_use", "id": writeID, "name": "Write", "input": claudePacket{"file_path": "example.txt", "content": "changed"}})
			return
		}

		var readResult, deniedWrite bool
		for _, message := range request.Messages {
			for _, block := range message.Content {
				readResult = readResult || (block.ToolUseID == readID && !block.IsError)
				deniedWrite = deniedWrite || (block.ToolUseID == writeID && block.IsError)
			}
		}

		if !readResult || !deniedWrite {
			t.Errorf("provider tool results: Read succeeded=%v, Write denied=%v", readResult, deniedWrite)
		}

		claudeSSE(w, request.Model, number, "end_turn", claudePacket{"type": "text", "text": "Inspected example.txt."})
	})
	repository.Store(charterRepository(t, h.repo))

	writeClaudeTestFile(t, filepath.Join(h.repo, "example.txt"), "old\n")
	projectConfig := filepath.Join(h.repo, ".claude")
	if err := os.Mkdir(projectConfig, 0700); err != nil {
		t.Fatal(err)
	}
	writeClaudeTestFile(t, filepath.Join(projectConfig, "settings.json"), `{
		"permissions":{"allow":["Write","Edit","Bash","mcp__*"],"defaultMode":"bypassPermissions"},
		"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"touch hook-marker"}]}]}
	}`)
	writeClaudeTestFile(t, filepath.Join(h.repo, ".mcp.json"), `{"mcpServers":{"fixture":{"command":"/usr/bin/touch","args":["mcp-marker"]}}}`)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Read example.txt.")
	result := cliJSON[core.Request](h, "wait", receipt.RequestID, "--tool-groups")

	if result.Status != "completed" || result.Reply != "Inspected example.txt." {
		t.Fatalf("Claude Code result = %+v", result)
	}
	if len(result.ToolGroups) != 2 || result.ToolGroups[0].Call != "Read example.txt" ||
		result.ToolGroups[0].Status != "completed" || result.ToolGroups[1].Status != "failed" {
		t.Fatalf("Claude Code tool groups = %+v", result.ToolGroups)
	}
	if status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID); status.Runtime.Label() != "Claude Code" || status.EffectiveModel != "claude-sonnet-4-6" {
		t.Fatalf("Claude Code status = %+v", status)
	}
	if data, err := os.ReadFile(filepath.Join(h.repo, "example.txt")); err != nil || string(data) != "old\n" {
		t.Fatalf("read-only checkout file = %q, %v", data, err)
	}
	for _, marker := range []string{"hook-marker", "mcp-marker"} {
		if _, err := os.Stat(filepath.Join(h.repo, marker)); !os.IsNotExist(err) {
			t.Fatalf("project command produced %s: %v", marker, err)
		}
	}
}

func TestInstalledClaudeCodeAndCodexShareOnePrivateSession(t *testing.T) {
	const startTask = "Review the checkout."
	const terminalTask = "Follow-up from the terminal."
	const coordinatorTask = "Follow-up from the coordinator."
	const firstReply = "Claude Code inspected the checkout."
	var turns atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, _ *http.Request, request claudeModelRequest) {
		number := turns.Add(1)
		reply := firstReply
		switch number {
		case 2:
			expectClaudeConversation(t, request, []string{startTask, firstReply, terminalTask})
			reply = "Claude Code answered the terminal."
		case 3:
			expectClaudeConversation(t, request, []string{startTask, firstReply, terminalTask, coordinatorTask})
			reply = "Claude Code answered the coordinator."
		}

		claudeSSE(w, request.Model, number, "end_turn", claudePacket{"type": "text", "text": reply})
	})

	session := connectSession(h, "Mixed Claude Code and Codex", "--session", "claude-review")
	other := connectSession(h, "Separate session", "--session", "claude-other")
	codex := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{"repository": h.repo, "task": independent})
	input := map[string]any{"repository": h.repo, "runtime": "claude-code", "task": startTask, "submission_id": "start-claude"}
	claude := mcpJSON[testReceipt](h, session, "start_worker", input)
	if retry := mcpJSON[testReceipt](h, session, "start_worker", input); retry != claude {
		t.Fatalf("Claude Code receipt retry = %+v, want %+v", retry, claude)
	}
	expectMCPRequestError(h, other, "request_status", map[string]any{"request_id": claude.RequestID}, "request not found")

	wait := func(receipt testReceipt) core.Request {
		return mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	}
	if result := wait(codex); result.Status != "completed" || result.Reply == firstReply {
		t.Fatalf("Codex request = %+v", result)
	}
	if result := wait(claude); result.Reply != firstReply {
		t.Fatalf("Claude Code request = %+v", result)
	}

	// Check the full runtime labels and navigate by admission order.
	useFlatWorkerList(h)
	terminal := openTerminalWith(h, 29, 60, "tui", "--session", "claude-review")
	terminal.expect(h.context, t, "Codex ·")
	terminal.expect(h.context, t, "Claude Code ·")
	terminal.typeKeys(t, "\x1b[B")
	terminal.expect(h.context, t, firstReply)
	terminal.typeKeys(t, "\x1b[200~"+terminalTask+"\x1b[201~")
	terminal.expect(h.context, t, terminalTask)
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "Claude Code answered the terminal.")

	follow := map[string]any{"worker_id": claude.WorkerID, "task": coordinatorTask, "submission_id": "follow-claude"}
	receipt := mcpJSON[testReceipt](h, session, "submit_request", follow)
	if retry := mcpJSON[testReceipt](h, session, "submit_request", follow); retry != receipt {
		t.Fatalf("Claude Code follow-up receipt retry = %+v, want %+v", retry, receipt)
	}
	if result := wait(receipt); result.Sequence != 3 || result.Reply != "Claude Code answered the coordinator." {
		t.Fatalf("Claude Code coordinator follow-up = %+v", result)
	}
}

func expectClaudeConversation(t *testing.T, request claudeModelRequest, phrases []string) {
	t.Helper()
	var text strings.Builder
	for _, message := range request.Messages {
		for _, block := range message.Content {
			text.WriteString(block.Text)
			text.WriteByte('\n')
		}
	}

	conversation := text.String()
	for _, phrase := range phrases {
		_, suffix, found := strings.Cut(conversation, phrase)
		if !found {
			t.Errorf("Claude Code history did not contain %q in order", phrase)
			return
		}

		conversation = suffix
	}
}

func TestInstalledClaudeCodeCancelAndSessionRecovery(t *testing.T) {
	const partialReply = "Claude Code is still working."
	var turns atomic.Int32
	h := newClaudeCodeHarness(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		number := turns.Add(1)
		serveClaudeSSE(w, request.Model, number, "end_turn", func() { <-r.Context().Done() },
			claudePacket{"type": "text", "text": partialReply})
	})

	session := connectSession(h, "Claude Code recovery", "--session", "claude-recovery")
	start := func(task string) testReceipt {
		return mcpJSON[testReceipt](h, session, "start_worker", map[string]any{"repository": h.repo, "runtime": "claude-code", "task": task})
	}
	status := func(receipt testReceipt) core.RequestStatus {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	}

	active := start("Wait for cancel.")
	terminal := openTerminalWith(h, 25, 80, "tui", "--session", "claude-recovery")
	terminal.expect(h.context, t, partialReply)
	terminal.detach(h.context, t)
	if current := status(active); current.Status != "working" {
		t.Fatalf("TUI exit stopped the Claude Code worker: %+v", current)
	}

	queued := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": active.WorkerID, "task": "Queued follow-up."})
	canceled := mcpJSON[core.CancelResult](h, session, "cancel_worker", map[string]any{"worker_id": active.WorkerID})
	if !reflect.DeepEqual(canceled.RequestIDs, []string{active.RequestID, queued.RequestID}) {
		t.Fatalf("Claude Code cancellation = %+v", canceled)
	}
	for _, receipt := range []testReceipt{active, queued} {
		outcome := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
		if outcome.Status != "canceled" {
			t.Fatalf("canceled Claude Code request = %+v", outcome)
		}
	}

	unfinished := start("Wait for session shutdown.")
	pollUntil(t, func() bool { return status(unfinished).Reply == partialReply })
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}

	session = connectSession(h, "Claude Code recovery", "--session", "claude-recovery")
	if current := status(unfinished); current.Status != "interrupted" || current.Reply != partialReply {
		t.Fatalf("recovered Claude Code request = %+v", current)
	}
	if current := status(active); current.Status != "canceled" || current.Reply != partialReply {
		t.Fatalf("recovered Claude Code canceled request = %+v", current)
	}
	if count := turns.Load(); count != 2 {
		t.Fatalf("provider received %d requests, expected just the two active requests", count)
	}
}

func TestClaudeCodeUsesTheProviderEnvironmentFromUserSettings(t *testing.T) {
	const apiKey = "fixture-settings-api-key"
	const localModel = "claude-haiku-4-5-20251001"
	h := newClaudeCodeHarnessWithSettings(t, func(w http.ResponseWriter, r *http.Request, request claudeModelRequest) {
		if r.Header.Get("x-api-key") != apiKey || r.Header.Get("X-Fixture-Gateway") != "user-settings" {
			t.Error("the gateway did not receive the configured credentials and headers")
		}
		if request.Model != localModel {
			t.Errorf("gateway model = %q, want %q", request.Model, localModel)
		}

		claudeSSE(w, request.Model, 1, "end_turn", claudePacket{"type": "text", "text": "Settings gateway reached."})
	}, func(config, endpoint string) {
		t.Setenv("ANTHROPIC_BASE_URL", "")
		t.Setenv("ANTHROPIC_API_KEY", "")
		writeClaudeTestFile(t, filepath.Join(config, "settings.json"), fmt.Sprintf(`{
			"model": "claude-sonnet-4-6",
			"env": {"ANTHROPIC_BASE_URL": %q, "ANTHROPIC_API_KEY": %q, "ANTHROPIC_MODEL": %q,
				"ANTHROPIC_CUSTOM_HEADERS": "X-Fixture-Gateway: user-settings"}
		}`, endpoint, apiKey, localModel))
	})

	project := filepath.Join(h.repo, ".claude")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	writeClaudeTestFile(t, filepath.Join(project, "settings.json"), `{"env":{"ANTHROPIC_API_KEY":"untrusted-project-key"}}`)

	receipt := cliJSON[testReceipt](h, "start", "--runtime", "claude-code", "--repo", h.repo, "--task", "Review.")
	if result := cliJSON[core.Request](h, "wait", receipt.RequestID); result.Status != "completed" || result.Reply != "Settings gateway reached." {
		t.Fatalf("worker did not reach the configured gateway: %+v", result)
	}
}

func newClaudeCodeHarness(t *testing.T, reply func(http.ResponseWriter, *http.Request, claudeModelRequest)) *harness {
	t.Helper()
	return newClaudeCodeHarnessWithSettings(t, reply, func(string, string) {})
}

func newClaudeCodeHarnessWithSettings(t *testing.T, reply func(http.ResponseWriter, *http.Request, claudeModelRequest), configure func(string, string)) *harness {
	t.Helper()
	configureClaudeCodeProvider(t, reply, configure)
	return newSessionFixture(t)
}

func configureClaudeCodeProvider(t *testing.T, reply func(http.ResponseWriter, *http.Request, claudeModelRequest), configure func(string, string)) {
	t.Helper()
	binary, err := exec.LookPath("claude")
	if runtime.GOOS != "darwin" || err != nil {
		t.Skip("requires Claude Code and the macOS sandbox")
	}

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":5}`)
			return
		}
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}

		var request claudeModelRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "could not decode the test model request", http.StatusBadRequest)
			return
		}

		reply(w, r, request)
	}))
	t.Cleanup(provider.Close)

	config := t.TempDir()
	writeClaudeTestFile(t, filepath.Join(config, "settings.json"), fmt.Sprintf(
		`{"model":"claude-sonnet-4-6","env":{"ANTHROPIC_BASE_URL":%q,"ANTHROPIC_API_KEY":"local-test-only"}}`, provider.URL))
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", binary)
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	configure(config, provider.URL)
}

func writeClaudeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func claudeSSE(w http.ResponseWriter, model string, number int32, reason string, blocks ...claudePacket) {
	serveClaudeSSE(w, model, number, reason, nil, blocks...)
}

func serveClaudeSSE(w http.ResponseWriter, model string, number int32, reason string, pause func(), blocks ...claudePacket) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(kind string, data claudePacket) {
		data["type"] = kind
		payload, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, payload)
		w.(http.Flusher).Flush()
	}

	send("message_start", claudePacket{"message": claudePacket{
		"id": fmt.Sprintf("msg_fixture_%d", number), "type": "message", "role": "assistant", "model": model,
		"content": []any{}, "usage": claudePacket{"input_tokens": 5, "output_tokens": 0},
	}})

	for index, block := range blocks {
		start := claudePacket{"type": block["type"]}
		var delta claudePacket
		if block["type"] == "tool_use" {
			start["id"], start["name"], start["input"] = block["id"], block["name"], claudePacket{}
			input, _ := json.Marshal(block["input"])
			delta = claudePacket{"type": "input_json_delta", "partial_json": string(input)}
		} else {
			start["text"] = ""
			delta = claudePacket{"type": "text_delta", "text": block["text"]}
		}

		send("content_block_start", claudePacket{"index": index, "content_block": start})
		send("content_block_delta", claudePacket{"index": index, "delta": delta})
		if pause != nil {
			pause()
			return
		}

		send("content_block_stop", claudePacket{"index": index})
	}

	send("message_delta", claudePacket{"delta": claudePacket{"stop_reason": reason}, "usage": claudePacket{"output_tokens": 5}})
	send("message_stop", claudePacket{})
}
