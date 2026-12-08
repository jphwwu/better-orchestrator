package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type sessionInfo struct {
	ID         string `json:"session_id"`
	IDSource   string `json:"session_id_source"`
	Label      string `json:"label"`
	StateDir   string `json:"state_directory"`
	Shared     bool   `json:"shared"`
	TUICommand string `json:"tui_command"`
}

func connectSession(h *harness, name string, args ...string) *mcp.ClientSession {
	h.t.Helper()
	command := h.command(append([]string{"mcp", "--name", name}, args...)...)
	command.Dir = h.repo
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-code", Version: "1.0.0"}, nil)
	session, err := client.Connect(h.context, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = session.Close() })
	return session
}

func listedSessions(h *harness) []sessionInfo {
	h.t.Helper()
	return cliJSON[struct {
		Sessions []sessionInfo `json:"sessions"`
	}](h, "sessions").Sessions
}

func TestEachMCPSessionOwnsPrivateWorkers(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("BETTER_ORCHESTRATOR_SESSION", "")
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	alpha := connectSession(h, "alpha")
	beta := connectSession(h, "beta")

	alphaInfo := mcpJSON[sessionInfo](h, alpha, "session_info", struct{}{})
	betaInfo := mcpJSON[sessionInfo](h, beta, "session_info", struct{}{})
	if alphaInfo.ID == "" || alphaInfo.ID == betaInfo.ID || alphaInfo.Shared || alphaInfo.Label != "alpha" {
		t.Fatalf("session descriptions: alpha %+v, beta %+v", alphaInfo, betaInfo)
	}
	if alphaInfo.IDSource != "random" || betaInfo.IDSource != "random" {
		t.Fatalf("default session ID sources: alpha %q, beta %q", alphaInfo.IDSource, betaInfo.IDSource)
	}
	if !strings.Contains(alphaInfo.TUICommand, " tui --session "+alphaInfo.ID+" --repo ") {
		t.Fatalf("TUI command = %q", alphaInfo.TUICommand)
	}
	if want := filepath.Join(h.stateDir, "sessions", alphaInfo.ID); alphaInfo.StateDir != want {
		t.Fatalf("session state directory = %q, want %q", alphaInfo.StateDir, want)
	}

	// A relative repository resolves against the coordinating agent's directory.
	receipt := mcpJSON[testReceipt](h, alpha, "start_worker", map[string]any{"repository": ".", "task": "Review alpha."})
	if result := mcpJSON[testRequest](h, alpha, "wait_for_reply", map[string]any{"request_id": receipt.RequestID}); result.Reply != reply {
		t.Fatalf("alpha result = %+v", result)
	}

	inspection := mcpJSON[core.RequestChanges](h, alpha, "request_changes", map[string]any{"request_id": receipt.RequestID})
	if inspection.RequestID != receipt.RequestID || inspection.WorkerID != receipt.WorkerID || inspection.Worktree.Unavailable != "No assigned worktree" {
		t.Fatalf("private request inspection: %+v", inspection)
	}

	workers := func(session *mcp.ClientSession) int {
		return len(mcpJSON[struct {
			Workers []json.RawMessage `json:"workers"`
		}](h, session, "list_workers", struct{}{}).Workers)
	}
	if workers(alpha) != 1 || workers(beta) != 0 {
		t.Fatalf("alpha lists %d workers, beta lists %d", workers(alpha), workers(beta))
	}
	shared := cliJSON[struct {
		Workers []json.RawMessage `json:"workers"`
	}](h, "list")
	if len(shared.Workers) != 0 {
		t.Fatalf("shared service lists another session's worker: %s", shared.Workers)
	}

	for name, call := range map[string]map[string]any{
		"submit_request":  {"worker_id": receipt.WorkerID, "task": "Intrude."},
		"request_status":  {"request_id": receipt.RequestID},
		"request_changes": {"request_id": receipt.RequestID},
		"cancel_worker":   {"worker_id": receipt.WorkerID},
		"close_worker":    {"worker_id": receipt.WorkerID},
	} {
		response, err := beta.CallTool(h.context, &mcp.CallToolParams{Name: name, Arguments: call})
		if err == nil && !response.IsError {
			t.Fatalf("beta reached alpha's worker with %s: %+v", name, response.StructuredContent)
		}
	}
	// The coordinator socket of the shared service does not reach session workers either.
	if output, err := h.command("status", receipt.RequestID).CombinedOutput(); err == nil {
		t.Fatalf("shared CLI read a session request: %s", output)
	}

	if output, err := h.command("changes", receipt.RequestID).CombinedOutput(); err == nil || !strings.Contains(string(output), "request not found") {
		t.Fatalf("shared CLI inspected a private request: %s (%v)", output, err)
	}

	listed := listedSessions(h)
	ids := []string{}
	for _, session := range listed {
		ids = append(ids, session.ID)
	}
	if len(listed) != 3 || !listed[0].Shared || !slices.Contains(ids, alphaInfo.ID) || !slices.Contains(ids, betaInfo.ID) {
		t.Fatalf("sessions = %+v", listed)
	}
	if _, err := os.Stat(filepath.Join(alphaInfo.StateDir, "coordinator.sock")); !os.IsNotExist(err) {
		t.Fatalf("a session must not expose a coordinator socket: %v", err)
	}

	terminal := openTerminalWith(h, 30, 120, "tui", "--session", alphaInfo.ID)
	terminal.expect(h.context, t, "alpha")
	terminal.expect(h.context, t, "beta")
	terminal.expect(h.context, t, "Review alpha.")
	terminal.expect(h.context, t, reply)

	// The user can still address the session's worker from the TUI.
	terminal.typeKeys(t, "User follow-up for alpha.\r")
	terminal.expect(h.context, t, "User · ")

	if err := alpha.Close(); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool {
		for _, session := range listedSessions(h) {
			if session.ID == alphaInfo.ID {
				return false
			}
		}
		return true
	})
	if _, err := os.Stat(filepath.Join(alphaInfo.StateDir, receipt.RequestID+".json")); err != nil {
		t.Fatalf("session history was not retained: %v", err)
	}
}

func TestResumedSessionRestoresItsWorkers(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	resume := func() *mcp.ClientSession {
		command := h.command("mcp", "--session", "resumable")
		command.Dir = h.repo
		client := mcp.NewClient(&mcp.Implementation{Name: "claude-code", Version: "1.0.0"}, nil)
		session, err := client.Connect(h.context, &mcp.CommandTransport{Command: command}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return session
	}

	first := resume()
	receipt := mcpJSON[testReceipt](h, first, "start_worker", map[string]any{"repository": h.repo, "task": "Remember me."})
	mcpJSON[testRequest](h, first, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})

	// A second process cannot take over a running session.
	command := h.command("mcp", "--session", "resumable")
	command.Stdin = strings.NewReader("")
	if output, err := command.CombinedOutput(); err == nil || !strings.Contains(string(output), "lock orchestrator service") {
		t.Fatalf("second owner of a running session: %v\n%s", err, output)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	var second *mcp.ClientSession
	pollUntil(t, func() bool {
		command := h.command("mcp", "--session", "resumable")
		command.Stdin = strings.NewReader("")
		output, _ := command.CombinedOutput()
		return !strings.Contains(string(output), "lock orchestrator service")
	})
	second = resume()
	result := mcpJSON[testRequest](h, second, "request_status", map[string]any{"request_id": receipt.RequestID})
	if result.Reply != reply {
		t.Fatalf("resumed session lost its history: %+v", result)
	}
}

func TestClaudeSessionRestoresWorkers(t *testing.T) {
	testConversationRestoresWorkers(t, "CLAUDE_CODE_SESSION_ID", "claude-session")
}

func TestCodexThreadRestoresWorkers(t *testing.T) {
	testConversationRestoresWorkers(t, "CODEX_THREAD_ID", "codex-thread")
}

func testConversationRestoresWorkers(t *testing.T, variable, source string) {
	t.Helper()
	const rawID = "d4c9e8a3-93fe-4e71-9c23-3d51c185b53b"
	t.Setenv("BETTER_ORCHESTRATOR_SESSION", "")
	t.Setenv(variable, rawID)
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	first := connectSession(h, "")
	firstInfo := mcpJSON[sessionInfo](h, first, "session_info", struct{}{})
	if len(firstInfo.ID) < 8 || firstInfo.IDSource != source || strings.Contains(firstInfo.ID, rawID) {
		t.Fatalf("derived session description = %+v", firstInfo)
	}

	if source == "codex-thread" && firstInfo.Label != "Codex · "+filepath.Base(h.repo)+" · "+firstInfo.ID[:8] {
		t.Fatalf("derived Codex label = %q", firstInfo.Label)
	}

	receipt := mcpJSON[testReceipt](h, first, "start_worker", map[string]any{"repository": h.repo, "task": "Remember this session."})
	mcpJSON[testRequest](h, first, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	requireNoOwnedWorkers(t, <-startDeliveryWait(h))

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	resumed := connectSession(h, "after restart")
	resumedInfo := mcpJSON[sessionInfo](h, resumed, "session_info", struct{}{})
	if resumedInfo.ID != firstInfo.ID || resumedInfo.IDSource != firstInfo.IDSource {
		t.Fatalf("resumed session description = %+v, want ID and source from %+v", resumedInfo, firstInfo)
	}

	result := mcpJSON[testRequest](h, resumed, "request_status", map[string]any{"request_id": receipt.RequestID})
	if result.Reply != reply {
		t.Fatalf("resumed session lost its history: %+v", result)
	}
}

func TestClaudeSessionIDsIsolateRunningOwners(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_SESSION", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "586be761-8e47-4395-9ae1-f301d8df576d")
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	first := connectSession(h, "alpha")
	alpha := mcpJSON[sessionInfo](h, first, "session_info", struct{}{})

	duplicate := h.command("mcp")
	duplicate.Stdin = strings.NewReader("")
	output, err := duplicate.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "session "+strconv.Quote(alpha.ID)+" already has a running owner") {
		t.Fatalf("second owner of %q: %v\n%s", alpha.ID, err, output)
	}

	h.env = append(h.env, "CLAUDE_CODE_SESSION_ID=b194df6c-d02c-4dfa-b072-ab44f40f076d")
	second := connectSession(h, "beta")
	beta := mcpJSON[sessionInfo](h, second, "session_info", struct{}{})
	if beta.ID == alpha.ID || beta.IDSource != "claude-session" {
		t.Fatalf("distinct Claude sessions should have distinct derived IDs: alpha %+v, beta %+v", alpha, beta)
	}
}

func TestSessionIDSourcePrefersExplicitID(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "3d74ec11-7313-4da8-b70f-631970d47764")
	t.Setenv("CODEX_THREAD_ID", "parent-thread")
	t.Setenv("BETTER_ORCHESTRATOR_SESSION", "environment-id")
	h := newHarness(t, http.HandlerFunc(scriptedReply))

	flag := connectSession(h, "flag", "--session", "flag-id")
	flagInfo := mcpJSON[sessionInfo](h, flag, "session_info", struct{}{})
	if flagInfo.ID != "flag-id" || flagInfo.IDSource != "explicit" {
		t.Fatalf("session selected by flag = %+v", flagInfo)
	}

	environment := connectSession(h, "environment")
	environmentInfo := mcpJSON[sessionInfo](h, environment, "session_info", struct{}{})
	if environmentInfo.ID != "environment-id" || environmentInfo.IDSource != "explicit" {
		t.Fatalf("session selected by environment = %+v", environmentInfo)
	}

	shared := mcpJSON[sessionInfo](h, connectMCP(h), "session_info", struct{}{})
	if shared.ID != "shared" || !shared.Shared || shared.IDSource != "" {
		t.Fatalf("shared session description = %+v", shared)
	}
}

func TestCLIStartsTheSharedServiceOnFirstUse(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	h.crash()

	env := slices.DeleteFunc(slices.Clone(h.env), func(entry string) bool {
		return strings.HasPrefix(entry, "BETTER_ORCHESTRATOR_NO_AUTOSTART=")
	})
	run := func(args ...string) []byte {
		command := h.command(args...)
		command.Env = env
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("CLI %v: %v\n%s", args, err, output)
		}
		return output
	}
	run("list")
	t.Cleanup(func() {
		data, err := os.ReadFile(filepath.Join(h.stateDir, "service.pid"))
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			_ = syscall.Kill(pid, syscall.SIGINT)
			deadline := time.Now().Add(10 * time.Second)
			for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
		}
	})

	var receipt testReceipt
	if err := json.Unmarshal(run("start", "--repo", h.repo, "--task", "Started on demand."), &receipt); err != nil {
		t.Fatal(err)
	}
	var result testRequest
	if err := json.Unmarshal(run("wait", receipt.RequestID), &result); err != nil || result.Reply != reply {
		t.Fatalf("result = %+v, %v", result, err)
	}
}
