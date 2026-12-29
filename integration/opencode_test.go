package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/processgroup"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenCodeStartExplainsMissingCLI(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", "/nonexistent/opencode")
	h := newSessionFixture(t)
	session := connectMCP(h)
	input := map[string]any{"runtime": "opencode", "repository": h.repo, "task": "Review the repository.", "submission_id": "missing-cli-1"}

	receipt := mcpJSON[testReceipt](h, session, "start_worker", input)
	if receipt.Runtime != "opencode" {
		t.Fatalf("MCP receipt runtime = %q, want opencode: %+v", receipt.Runtime, receipt)
	}
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if result.Status != "failed" || !strings.Contains(result.Error, "Install OpenCode") {
		t.Fatalf("MCP missing runtime result = %+v", result)
	}

	cliReceipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo,
		"--task", "Review the repository.", "--submission-id", "missing-cli-1")
	if cliReceipt != receipt {
		t.Fatalf("CLI receipt = %+v, MCP receipt = %+v", cliReceipt, receipt)
	}
	if output, err := h.command("status", cliReceipt.RequestID).CombinedOutput(); err != nil || !strings.Contains(string(output), "Install OpenCode") {
		t.Fatalf("CLI missing runtime result = %v: %s", err, output)
	}
}

func TestCodexAndOpenCodeShareATabAndKeepTheirOwnConversations(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "Runtime review", "--session", "runtime-review")
	bystander := connectSession(h, "Other session", "--session", "runtime-other")
	nativeInput := map[string]any{"repository": h.repo, "task": independent, "submission_id": "native-start"}
	codex := mcpJSON[testReceipt](h, session, "start_worker", nativeInput)
	nativeInput["runtime"] = "codex"
	if retry := mcpJSON[testReceipt](h, session, "start_worker", nativeInput); retry != codex {
		t.Fatalf("explicit Codex retry = %+v, want %+v", retry, codex)
	}

	openInput := map[string]any{"runtime": "opencode", "repository": h.repo, "task": "Review with OpenCode.", "submission_id": "open-start", "model": "openai/reviewer"}
	open := mcpJSON[testReceipt](h, session, "start_worker", openInput)
	if retry := mcpJSON[testReceipt](h, session, "start_worker", openInput); retry != open {
		t.Fatalf("OpenCode retry = %+v, want %+v", retry, open)
	}
	openInput["runtime"] = "codex"
	expectMCPRequestError(h, session, "start_worker", openInput, "submission ID is already associated")
	for _, worker := range []testReceipt{codex, open} {
		expectMCPRequestError(h, bystander, "request_status", map[string]any{"request_id": worker.RequestID}, "request not found")
		expectMCPRequestError(h, bystander, "submit_request", map[string]any{"worker_id": worker.WorkerID, "task": "Other session."}, "worker not found")
	}

	wait := func(receipt testReceipt) core.Request {
		return mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID, "include_tool_groups": true})
	}
	if native := wait(codex); native.Status != "completed" || strings.Contains(native.Reply, "OpenCode fixture") {
		t.Fatalf("Codex result = %+v", native)
	}
	first := wait(open)
	if first.Status != "completed" || first.Reply != "OpenCode fixture: Review with OpenCode." || len(first.ToolGroups) != 1 || first.ToolGroups[0].Output != "README contents" {
		t.Fatalf("OpenCode result = %+v", first)
	}

	// Check the full runtime labels and navigate by admission order.
	useFlatWorkerList(h)
	terminal := openTerminalWith(h, 29, 50, "tui", "--session", "runtime-review")
	terminal.expect(h.context, t, "Codex ·")
	terminal.expect(h.context, t, "OpenCode ·")
	terminal.typeKeys(t, "\x1b[B")
	terminal.typeKeys(t, "\x05") // Ctrl+E opens the details behind the one-line header.
	terminal.expect(h.context, t, "OpenCode · openai · reviewer")
	terminal.typeKeys(t, "\x05")
	// The finished request is folded into its summary; open it to see the tool group.
	terminal.expect(h.context, t, "▸ 1 step")
	terminal.typeKeys(t, "\x1b[1;3B\x1b\r")
	terminal.expect(h.context, t, "Read README")
	terminal.typeKeys(t, "\x1b[200~Terminal question.\x1b[201~")
	terminal.expect(h.context, t, "Terminal question.")
	terminal.typeKeys(t, "\r")
	terminal.expect(h.context, t, "OpenCode fixture: Terminal question.")
	follow := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": open.WorkerID, "task": "Follow up from coordinator."})
	if next := wait(follow); next.Sequence != 3 || next.Reply != "OpenCode fixture: Follow up from coordinator." {
		t.Fatalf("coordinator follow-up = %+v", next)
	}

	shared := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", "Shared review.")
	if result := cliJSON[core.Request](h, "wait", shared.RequestID); result.Reply != "OpenCode fixture: Shared review." {
		t.Fatalf("shared CLI result = %+v", result)
	}
	if status := cliJSON[core.RequestStatus](h, "status", shared.RequestID); status.Runtime != core.RuntimeOpenCode || status.Provider != "openai" || status.EffectiveModel != "default-reviewer" {
		t.Fatalf("shared status = %+v", status)
	}
}

func TestOpenCodeCancelAndSessionRecovery(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "Resumable OpenCode", "--session", "open-resume")

	start := func(task string) testReceipt {
		return mcpJSON[testReceipt](h, session, "start_worker", map[string]any{"repository": h.repo, "runtime": "opencode", "task": task})
	}
	status := func(receipt testReceipt) core.RequestStatus {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	}
	active := start("Wait for cancel.")
	terminal := openTerminalWith(h, 25, 80, "tui", "--session", "open-resume")
	terminal.expect(h.context, t, "Working on the first request.")
	terminal.detach(h.context, t)
	if before := status(active); before.Status != "working" {
		t.Fatalf("TUI exit stopped its worker: %+v", before)
	}
	queued := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{"worker_id": active.WorkerID, "task": "Queued follow-up."})
	canceled := mcpJSON[core.CancelResult](h, session, "cancel_worker", map[string]any{"worker_id": active.WorkerID})
	if len(canceled.RequestIDs) != 2 || canceled.RequestIDs[0] != active.RequestID || canceled.RequestIDs[1] != queued.RequestID {
		t.Fatalf("cancel result = %+v", canceled)
	}
	for _, current := range []testReceipt{active, queued} {
		if outcome := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": current.RequestID}); outcome.Status != "canceled" {
			t.Fatalf("cancelled request = %+v", outcome)
		}
	}

	unfinished := start("Wait for cancel.")
	pollUntil(t, func() bool { return status(unfinished).Reply == "Working on the first request." })
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool {
		for _, candidate := range listedSessions(h) {
			if candidate.ID == "open-resume" {
				return false
			}
		}
		return true
	})
	session = connectSession(h, "Resumable OpenCode", "--session", "open-resume")
	if after := status(unfinished); after.Status != "interrupted" || after.Runtime != core.RuntimeOpenCode || after.Reply != "Working on the first request." {
		t.Fatalf("restored unfinished request = %+v", after)
	}
	if after := status(active); after.Status != "canceled" || after.Reply != "Working on the first request." {
		t.Fatalf("restored cancelled request = %+v", after)
	}
}

func TestOpenCodeReturnsActionableProviderErrorsWithoutCredentials(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "OpenCode errors")
	input := map[string]any{"repository": h.repo, "runtime": "opencode", "model": "missing/reviewer", "task": "Review.", "submission_id": "model-error-1"}
	rejected := mcpJSON[testReceipt](h, session, "start_worker", input)
	if rejected.Runtime != "opencode" {
		t.Fatalf("rejected model receipt runtime = %q, want opencode: %+v", rejected.Runtime, rejected)
	}
	failure := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": rejected.RequestID})
	if failure.Status != "failed" || !strings.Contains(failure.Error, "could not set the model option") ||
		!strings.Contains(failure.Error, "Provider message: Invalid model") {
		t.Fatalf("unsupported model start = %+v", failure)
	}
	workers := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers
	if len(workers) != 0 {
		t.Fatalf("rejected model start left a worker: %+v", workers)
	}

	input["model"], input["task"] = "openai/reviewer", "Authentication failure."
	input["submission_id"] = "auth-error-1"
	start := mcpJSON[testReceipt](h, session, "start_worker", input)
	failed := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": start.RequestID})
	if failed.Status != "failed" || !strings.Contains(failed.Error, "opencode auth login") || strings.Contains(failed.Error, "fixture-secret") {
		t.Fatalf("provider authentication error = %+v", failed)
	}
}

func TestOpenCodePassesTheProviderCauseThroughWithoutCredentials(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "OpenCode provider cause")
	input := map[string]any{"repository": h.repo, "runtime": "opencode", "model": "opencode/glm-5.3",
		"task": "Provider balance failure.", "submission_id": "balance-error-1"}
	start := mcpJSON[testReceipt](h, session, "start_worker", input)
	failed := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": start.RequestID})
	if failed.Status != "failed" {
		t.Fatalf("provider failure = %+v", failed)
	}
	for _, want := range []string{"ACP code -32603", "Insufficient balance", "OpenCode Go covers only", "Did you mean `opencode-go/glm-5.3`?"} {
		if !strings.Contains(failed.Error, want) {
			t.Errorf("provider failure %q lacks %q", failed.Error, want)
		}
	}
	for _, secret := range []string{"fixture-bearer-secret", "fixtureAPIkey1234567890"} {
		if strings.Contains(failed.Error, secret) {
			t.Errorf("provider failure leaked %q: %q", secret, failed.Error)
		}
	}

	status := mcpJSON[core.Request](h, session, "request_status", map[string]any{"request_id": start.RequestID})
	if !strings.Contains(status.Error, "Insufficient balance") {
		t.Fatalf("status lacks the provider cause: %+v", status)
	}
}

func TestOpenCodeEffortSelectsSupportedVariantsAndRejectsUnsupportedPairs(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_EFFORT_VALUES", "low,high")
	t.Setenv("BO_TEST_OPENCODE_EFFORT_CURRENT", "low")
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	h := newOpenCodeFixture(t)
	session := connectSession(h, "Effort variants")

	unsupported := map[string]any{"repository": h.repo, "runtime": "opencode", "model": "openai/reviewer",
		"effort": "medium", "task": "Run with medium.", "submission_id": "effort-unsupported-1"}
	receipt := mcpJSON[testReceipt](h, session, "start_worker", unsupported)
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if result.Status != "failed" || !strings.Contains(result.Error, "unsupported reasoning effort") {
		t.Fatalf("unsupported effort start = %+v", result)
	}

	supported := map[string]any{"repository": h.repo, "runtime": "opencode", "model": "openai/reviewer",
		"effort": "high", "task": "Run with high.", "submission_id": "effort-supported-1"}
	high := mcpJSON[testReceipt](h, session, "start_worker", supported)
	if high.RequestID == receipt.RequestID || high.WorkerID == receipt.WorkerID {
		t.Fatalf("the supported submission reused the failed start: %+v vs %+v", high, receipt)
	}
	highResult := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": high.RequestID})
	if highResult.Status != "completed" {
		t.Fatalf("supported effort start = %+v", highResult)
	}
	// The sandboxed fixture cannot write files, so it reports the applied
	// configuration back through its reply.
	if !strings.Contains(highResult.Reply, "effort=high") {
		t.Fatalf("the supported effort did not reach the ACP session: %+v", highResult)
	}
}

func TestOpenCodeEffortIsRejectedForModelsWithoutVariants(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "Effort without variants")
	input := map[string]any{"repository": h.repo, "runtime": "opencode", "model": "openai/reviewer",
		"effort": "high", "task": "Run with high.", "submission_id": "effort-unavailable-1"}
	receipt := mcpJSON[testReceipt](h, session, "start_worker", input)
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if result.Status != "failed" || !strings.Contains(result.Error, "does not offer reasoning effort") {
		t.Fatalf("effort without variants = %+v", result)
	}
}

// testOpenCodeBinary selects the OpenCode executable under test, mirroring
// BETTER_ORCHESTRATOR_TEST_CODEX for Codex.
func testOpenCodeBinary(t *testing.T) string {
	t.Helper()

	binary := os.Getenv("BETTER_ORCHESTRATOR_TEST_OPENCODE")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("opencode")
		if err != nil {
			t.Skip("install OpenCode 2.4 or 2.5 or set BETTER_ORCHESTRATOR_TEST_OPENCODE")
		}
	}

	return binary
}

func TestOpenCodeRecoveryDeletesItsAbandonedNativeSession(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	// OpenCode reports the abandoned sessions as not found, so they retire.
	t.Setenv("BO_TEST_OPENCODE_RESUME", "unknown")
	t.Setenv("BO_TEST_OPENCODE_DELETE_ONCE", "1")
	h := newOpenCodeFixture(t)
	session := connectSession(h, "Native session recovery", "--session", "native-recovery")
	type workerState struct {
		ID              string `json:"id"`
		NativeSessionID string `json:"native_session_id"`
	}
	listed := func() []workerState {
		return mcpJSON[struct {
			Workers []workerState `json:"workers"`
		}](h, session, "list_workers", struct{}{}).Workers
	}

	first := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Start the native session.", "submission_id": "native-1",
	})
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": first.RequestID}); result.Status != "completed" {
		t.Fatalf("first native session request = %+v", result)
	}
	other := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Keep an unrelated session.", "submission_id": "native-other",
	})
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": other.RequestID}); result.Status != "completed" {
		t.Fatalf("unrelated session request = %+v", result)
	}

	states := listed()
	owned, unrelated := states[0].NativeSessionID, states[1].NativeSessionID
	if owned == "" || owned == unrelated {
		t.Fatalf("the workers did not record distinct native sessions: %+v", states)
	}
	stateOf := func(workerID string) workerState {
		for _, state := range listed() {
			if state.ID == workerID {
				return state
			}
		}
		t.Fatalf("worker %s is not listed", workerID)
		return workerState{}
	}

	// Restarting the service abandons both stored sessions.
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool {
		for _, candidate := range listedSessions(h) {
			if candidate.ID == "native-recovery" {
				return false
			}
		}
		return true
	})
	session = connectSession(h, "Native session recovery", "--session", "native-recovery")

	// The replacement session retires the owned orphan before its prompt,
	// retrying the failed first deletion attempt.
	follow := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{
		"worker_id": first.WorkerID, "task": "Continue after the restart.", "submission_id": "native-follow-1",
	})
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": follow.RequestID})
	if result.Status != "completed" {
		t.Fatalf("recovered request = %+v", result)
	}
	if !strings.Contains(result.Reply, "deleted="+owned) {
		t.Fatalf("the abandoned native session was not removed: %q", result.Reply)
	}
	if strings.Contains(result.Reply, "deleted="+unrelated) {
		t.Fatalf("the removal touched an unrelated session: %q", result.Reply)
	}
	if state := stateOf(first.WorkerID); state.NativeSessionID == "" || state.NativeSessionID == owned {
		t.Fatalf("the worker did not record its replacement session: %+v", state)
	}
	if state := stateOf(other.WorkerID); state.NativeSessionID != unrelated {
		t.Fatalf("the unrelated worker lost its session: %+v", state)
	}

	// An orphan that another client already removed still retires cleanly.
	info := mcpJSON[sessionInfo](h, session, "session_info", struct{}{})
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool {
		for _, candidate := range listedSessions(h) {
			if candidate.ID == "native-recovery" {
				return false
			}
		}
		return true
	})
	recordPath := filepath.Join(info.StateDir, "worker."+follow.WorkerID+".json")
	editHistorySection(t, recordPath, "worker", func(worker map[string]json.RawMessage) {
		worker["native_session_id"] = json.RawMessage(`"fixture-session-removed-elsewhere"`)
	})

	session = connectSession(h, "Native session recovery", "--session", "native-recovery")
	second := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{
		"worker_id": first.WorkerID, "task": "Continue once more.", "submission_id": "native-follow-2",
	})
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": second.RequestID}); result.Status != "completed" ||
		!strings.Contains(result.Reply, "deleted=fixture-session-removed-elsewhere") {
		t.Fatalf("removing an already-absent session failed: %+v", result)
	}
	if state := stateOf(first.WorkerID); state.NativeSessionID == "fixture-session-removed-elsewhere" {
		t.Fatalf("the stale session id was not replaced: %+v", state)
	}
}

func TestOpenCodeRecoveryKeepsReplacementWhenDeletionFails(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_ECHO", "1")
	// OpenCode reports the abandoned sessions as not found, so they retire.
	t.Setenv("BO_TEST_OPENCODE_RESUME", "unknown")
	h := newOpenCodeFixture(t)
	const sessionID = "retry-native-cleanup"
	session := connectSession(h, "Native cleanup retries", "--session", sessionID)

	readOwned := func(workerID string) core.Worker {
		t.Helper()
		info := mcpJSON[sessionInfo](h, session, "session_info", struct{}{})
		var record struct{ Worker core.Worker }
		data, err := os.ReadFile(filepath.Join(info.StateDir, "worker."+workerID+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		return record.Worker
	}
	restart := func() {
		t.Helper()
		if err := session.Close(); err != nil {
			t.Fatal(err)
		}
		pollUntil(t, func() bool {
			return !slices.ContainsFunc(listedSessions(h), func(candidate sessionInfo) bool { return candidate.ID == sessionID })
		})
		session = connectSession(h, "Native cleanup retries", "--session", sessionID)
	}
	wait := func(receipt testReceipt) core.Request {
		t.Helper()
		result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
		if result.Status != "completed" {
			t.Fatalf("request did not complete: %+v", result)
		}
		return result
	}

	first := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Start the original session.",
	})
	wait(first)
	original := readOwned(first.WorkerID).NativeSessionID
	if original == "" {
		t.Fatal("the original native session ID was not recorded")
	}

	h.env = append(h.env, "BO_TEST_OPENCODE_DELETE_BLOCKED=1")
	restart()
	next := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{
		"worker_id": first.WorkerID, "task": "Continue while cleanup is blocked.",
	})
	wait(next)
	replacement := readOwned(next.WorkerID)
	if replacement.NativeSessionID == "" || replacement.NativeSessionID == original ||
		!slices.Equal(replacement.AbandonedSessionIDs, []string{original}) {
		t.Fatalf("expected ownership of both sessions, got %+v", replacement)
	}

	h.env = h.env[:len(h.env)-1]
	restart()
	last := mcpJSON[testReceipt](h, session, "submit_request", map[string]any{
		"worker_id": first.WorkerID, "task": "Continue after cleanup becomes available.",
	})
	reply := wait(last).Reply
	for _, id := range []string{original, replacement.NativeSessionID} {
		if !strings.Contains(reply, "deleted="+id) {
			t.Errorf("session %s was not removed: %q", id, reply)
		}
	}
	if remaining := readOwned(last.WorkerID).AbandonedSessionIDs; len(remaining) != 0 {
		t.Fatalf("removed sessions still marked for retry: %v", remaining)
	}
}

func TestInstalledOpenCodeRetiresAnUnresumableNativeSessionAfterRestart(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)

	loginDatabase := filepath.Join(t.TempDir(), "native-login.db")
	var readSent atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"reviewer","object":"model"}]}`)
			return
		}
		var payload struct {
			Tools []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "decode provider request", http.StatusBadRequest)
			return
		}
		hasRead := false
		for _, tool := range payload.Tools {
			if tool.Function.Name == "read" {
				hasRead = true
			}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		sequence := 1
		if hasRead && readSent.CompareAndSwap(false, true) {
			writeOpenCodeChunk(w, sequence, map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "read-marker", "type": "function",
				"function": map[string]string{"name": "read", "arguments": `{"path":"README.md"}`}}}}, "tool_calls")
			writeOpenCodeChunk(w, sequence, map[string]any{}, "stop")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}

		writeOpenCodeChunk(w, sequence, map[string]any{"role": "assistant", "content": "Native session review complete."}, nil)
		writeOpenCodeChunk(w, sequence, map[string]any{}, "stop")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	profile := t.TempDir()
	configPath := filepath.Join(profile, "open-profile.json")
	config := fmt.Sprintf(`{
		"model":"fixture/reviewer",
		"providers":{"fixture":{"name":"OpenAI-compatible fixture","env":["ORCHESTRATOR_TEST_PROVIDER_KEY"],
			"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":%q},
			"models":{"reviewer":{"name":"Reviewer","capabilities":{"toolCall":true}}}}}
	}`, server.URL+"/v1")
	writeOpenCodeFixtureFile(t, configPath, config)
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", binary)
	t.Setenv("OPENCODE_DB", loginDatabase)
	t.Setenv("OPENCODE_CONFIG", configPath)
	t.Setenv("OPENCODE_CONFIG_DIR", profile)
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	t.Setenv("XDG_DATA_HOME", profile)
	t.Setenv("OPENCODE_DISABLE_MODELS_FETCH", "1")
	t.Setenv("ORCHESTRATOR_TEST_PROVIDER_KEY", "local-test-provider-credential")
	h := newSessionFixture(t)

	// An unrelated session stays in the native storage throughout.
	unrelated := exec.Command(binary, "--standalone", "api", "session.create", "--data",
		`{"title":"Unrelated native session","model":{"providerID":"fixture","id":"reviewer"}}`)
	unrelated.Dir = filepath.Dir(loginDatabase)
	unrelated.Env = append(os.Environ(),
		"TMPDIR="+filepath.Dir(loginDatabase),
		"XDG_CACHE_HOME="+filepath.Join(filepath.Dir(loginDatabase), "cache"),
		"XDG_STATE_HOME="+filepath.Join(filepath.Dir(loginDatabase), "state"),
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
	)
	if output, err := unrelated.CombinedOutput(); err != nil {
		t.Fatalf("create the unrelated OpenCode session: %v\n%s", err, output)
	}

	worker := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", "Review for the native session record.")
	if result := cliJSON[core.Request](h, "wait", worker.RequestID); result.Status != "completed" {
		t.Fatalf("native session request = %+v", result)
	}
	listing := cliJSON[struct {
		Workers []struct {
			ID              string `json:"id"`
			NativeSessionID string `json:"native_session_id"`
		} `json:"workers"`
	}](h, "list")
	if len(listing.Workers) != 1 || listing.Workers[0].NativeSessionID == "" {
		t.Fatalf("the worker did not record its native session: %+v", listing)
	}
	native := listing.Workers[0].NativeSessionID
	if sessions := nativeSessions(t, loginDatabase, native); sessions != 1 {
		t.Fatalf("the worker session is missing from the native storage: %d rows", sessions)
	}

	// Restarting leaves the worker's stored session in the native storage,
	// where the first follow-up resumes it instead of replacing it.
	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	h.startService()

	follow := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Continue after the restart.")
	if result := cliJSON[core.Request](h, "wait", follow.RequestID); result.Status != "completed" {
		t.Fatalf("recovered request = %+v", result)
	}
	if sessions := nativeSessions(t, loginDatabase, native); sessions != 1 {
		t.Fatalf("the resumed native session is missing from the storage: %d rows", sessions)
	}
	listing = cliJSON[struct {
		Workers []struct {
			ID              string `json:"id"`
			NativeSessionID string `json:"native_session_id"`
		} `json:"workers"`
	}](h, "list")
	if len(listing.Workers) != 1 || listing.Workers[0].NativeSessionID != native {
		t.Fatalf("the worker did not keep its resumed session: %+v", listing)
	}
	stored, err := exec.Command("/usr/bin/sqlite3", "-batch", "-readonly", loginDatabase,
		"SELECT count(*) FROM session_v2 WHERE title = 'Unrelated native session'").Output()
	if err != nil || strings.TrimSpace(string(stored)) != "1" {
		t.Fatalf("the unrelated session was removed: %v: %s", err, stored)
	}

	// A session id that another client already removed still retires
	// cleanly: deleting a session that does not exist succeeds.
	recordPath := filepath.Join(h.stateDir, "worker."+follow.WorkerID+".json")
	editHistorySection(t, recordPath, "worker", func(worker map[string]json.RawMessage) {
		worker["native_session_id"] = json.RawMessage(`"ses_removed_by_another_client"`)
	})
	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	h.startService()

	staleFollow := cliJSON[testReceipt](h, "submit", "--worker", worker.WorkerID, "--task", "Continue once more.")
	if result := cliJSON[core.Request](h, "wait", staleFollow.RequestID); result.Status != "completed" {
		t.Fatalf("already-removed retirement failed the request: %+v", result)
	}
	listing = cliJSON[struct {
		Workers []struct {
			ID              string `json:"id"`
			NativeSessionID string `json:"native_session_id"`
		} `json:"workers"`
	}](h, "list")
	if len(listing.Workers) != 1 || listing.Workers[0].NativeSessionID == "ses_removed_by_another_client" ||
		listing.Workers[0].NativeSessionID == "" {
		t.Fatalf("the stale session id was not replaced: %+v", listing)
	}
}

func nativeSessions(t *testing.T, database, sessionID string) int {
	t.Helper()

	stored, err := exec.Command("/usr/bin/sqlite3", "-batch", "-readonly", database,
		"SELECT count(*) FROM session_v2 WHERE id = '"+strings.ReplaceAll(sessionID, "'", "''")+"'").Output()
	if err != nil {
		t.Fatalf("query the native session storage: %v: %s", err, stored)
	}

	count, err := strconv.Atoi(strings.TrimSpace(string(stored)))
	if err != nil {
		t.Fatalf("parse the native session count %q: %v", stored, err)
	}

	return count
}

func TestInstalledOpenCodeReceivesRepositoryInstructions(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)
	const instruction = "Every review of this repository must mention the coconut convention."
	var carriesTask atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"reviewer","object":"model"}]}`)
			return
		}
		var payload struct {
			Tools    []struct{ Function struct{ Name string } }
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "decode provider request", http.StatusBadRequest)
			return
		}
		instructions := false
		for _, message := range payload.Messages {
			content := string(message.Content)
			if strings.Contains(content, instruction) {
				instructions = true
			}
			if message.Role == "user" && strings.Contains(content, "Review the conventions.") &&
				!strings.Contains(content, "Reply with only the title") {
				carriesTask.Store(true)
			}
		}
		if carriesTask.Load() && !instructions {
			t.Error("the repository instructions did not reach the conversation request")
		}

		w.Header().Set("Content-Type", "text/event-stream")
		sequence := 1
		writeOpenCodeChunk(w, sequence, map[string]any{"role": "assistant", "content": "Convention review complete."}, nil)
		writeOpenCodeChunk(w, sequence, map[string]any{}, "stop")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	profile := t.TempDir()
	configPath := filepath.Join(profile, "open-profile.json")
	config := fmt.Sprintf(`{
		"model":"fixture/reviewer",
		"providers":{"fixture":{"name":"OpenAI-compatible fixture","env":["ORCHESTRATOR_TEST_PROVIDER_KEY"],
			"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":%q},
			"models":{"reviewer":{"name":"Reviewer","capabilities":{"toolCall":true}}}}}
	}`, server.URL+"/v1")
	writeOpenCodeFixtureFile(t, configPath, config)
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", binary)
	t.Setenv("OPENCODE_DB", "")
	t.Setenv("OPENCODE_CONFIG", configPath)
	t.Setenv("OPENCODE_CONFIG_DIR", profile)
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	t.Setenv("XDG_DATA_HOME", profile)
	t.Setenv("OPENCODE_DISABLE_MODELS_FETCH", "1")
	t.Setenv("ORCHESTRATOR_TEST_PROVIDER_KEY", "local-test-provider-credential")
	h := newSessionFixture(t)

	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, "AGENTS.md"), "# Repository instructions\n\n"+instruction+"\n")
	if err := os.MkdirAll(filepath.Join(h.repo, ".opencode"), 0700); err != nil {
		t.Fatal(err)
	}
	before := gitInCheckout(h, h.repo, "status", "--porcelain")

	worker := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", "Review the conventions.")
	if result := cliJSON[core.Request](h, "wait", worker.RequestID); result.Status != "completed" || result.Reply != "Convention review complete." {
		t.Fatalf("repository instruction request = %+v", result)
	}
	if after := gitInCheckout(h, h.repo, "status", "--porcelain"); after != before {
		t.Fatalf("the read-only worker changed its checkout: %s", after)
	}
	if !carriesTask.Load() {
		t.Fatal("the conversation request never carried the task")
	}
}

func TestOpenCodeElicitationAnswersDeclinesAndExpires(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectMCP(h)
	status := func(receipt testReceipt) core.RequestStatus {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	}
	pendingQuestion := func(receipt testReceipt) core.Question {
		var question core.Question
		pollUntil(t, func() bool {
			current := status(receipt)
			if current.Status == "failed" || current.Status == "completed" {
				t.Fatalf("worker ended before its question: %+v", current)
			}
			if len(current.Questions) != 1 || current.Questions[0].State != "pending" {
				return false
			}

			question = current.Questions[0]
			return true
		})
		if len(question.Prompts) != 1 || question.Prompts[0].ID != "approach" {
			t.Fatalf("elicitation prompts = %+v", question.Prompts)
		}
		if len(question.Prompts[0].Options) != 2 {
			t.Fatalf("elicitation options = %+v", question.Prompts[0].Options)
		}

		return question
	}

	answered := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Elicitation probe.", "submission_id": "elicit-answer-1",
	})
	pendingQuestion(answered)
	terminal := openTerminal(h)
	terminal.expect(h.context, t, "awaiting answer")
	terminal.typeKeys(t, "\x1bOR") // F3
	terminal.expect(h.context, t, "Bold approach")
	terminal.typeKeys(t, "\x1b[B\r\r")
	terminal.expect(h.context, t, "answered by the user in the TUI")
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": answered.RequestID}); result.Status != "completed" ||
		result.Reply != `The form content was {"approach":"bold"}.` {
		t.Fatalf("answered elicitation request = %+v", result)
	}
	if answeredStatus := status(answered); len(answeredStatus.Questions) != 1 || answeredStatus.Questions[0].State != "answered" {
		t.Fatalf("answered question state = %+v", answeredStatus.Questions)
	}

	declined := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Elicitation probe.", "submission_id": "elicit-decline-1",
	})
	question := pendingQuestion(declined)
	if err := declineQuestionHTTP(h, question.ID); err != nil {
		t.Fatal(err)
	}
	if result := waitUntilEnded(h, session, declined.RequestID); result.Status != "completed" ||
		result.Reply != "The form was declined." {
		t.Fatalf("declined elicitation request = %+v", result)
	}
	if declinedStatus := status(declined); len(declinedStatus.Questions) != 1 || declinedStatus.Questions[0].State != "declined" {
		t.Fatalf("declined question state = %+v", declinedStatus.Questions)
	}

	// A canceled request expires its pending question.
	expired := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Elicitation probe.", "submission_id": "elicit-cancel-1",
	})
	pendingQuestion(expired)
	mcpJSON[core.CancelResult](h, session, "cancel_worker", map[string]any{"worker_id": expired.WorkerID})
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": expired.RequestID}); result.Status != "canceled" {
		t.Fatalf("canceled elicitation request = %+v", result)
	}
	expiredStatus := status(expired)
	if len(expiredStatus.Questions) != 1 || expiredStatus.Questions[0].State != "expired" {
		t.Fatalf("expired question state = %+v", expiredStatus.Questions)
	}
}

func TestOpenCodeElicitationReturnsTypedAnswersAndDeclinesUnsupportedForms(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectMCP(h)
	status := func(receipt testReceipt) core.RequestStatus {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	}

	typed := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Typed elicitation probe.", "submission_id": "elicit-typed-1",
	})
	var question core.Question
	pollUntil(t, func() bool {
		current := status(typed)
		if len(current.Questions) != 1 || current.Questions[0].State != "pending" {
			return false
		}

		question = current.Questions[0]
		return true
	})

	// The custom-answer property folds into the prompt it belongs to, and the
	// prompts keep the order of the schema.
	var ids []string
	for _, prompt := range question.Prompts {
		ids = append(ids, prompt.ID)
	}
	if !slices.Equal(ids, []string{"count", "ratio", "confirm", "tags", "note"}) {
		t.Fatalf("prompt IDs = %v", ids)
	}
	count, ratio, confirm, tags := question.Prompts[0], question.Prompts[1], question.Prompts[2], question.Prompts[3]
	if count.Kind != "integer" || count.Optional || ratio.Kind != "number" || !ratio.Optional ||
		len(confirm.Options) != 2 || confirm.Optional || !tags.Multiple || !tags.IsOther || !tags.Optional || tags.Options[0].Label != "Tag X" {
		t.Fatalf("typed prompts = %+v", question.Prompts)
	}

	answer := func(body string) error {
		return questionHTTP(h, http.MethodPost, "/questions/"+url.PathEscape(question.ID)+"/answer", strings.NewReader(body))
	}
	for _, refused := range []struct{ body, reason string }{
		{`{"count":"abc","confirm":"true"}`, "whole number"},
		{`{"count":"12","confirm":"true"}`, "at most 9"},
		{`{"count":"3","confirm":"maybe"}`, "choose an option"},
		{`{"count":"3"}`, "answer each prompt"},
		{`{"count":"3","confirm":"true","other":"x"}`, "only the prompts shown"},
	} {
		if err := answer(refused.body); err == nil || !strings.Contains(err.Error(), refused.reason) {
			t.Fatalf("answer %s = %v, want a refusal mentioning %q", refused.body, err, refused.reason)
		}
		if current := status(typed); len(current.Questions) != 1 || current.Questions[0].State != "pending" {
			t.Fatalf("a refused answer must leave the question pending: %+v", current.Questions)
		}
	}

	// A single answer may still be a plain string, as before multiple answers.
	if err := answer(`{"count":"3","ratio":"0.5","confirm":"true","tags":["x","my own"],"note":"hi"}`); err != nil {
		t.Fatal(err)
	}
	const content = `{"confirm":true,"count":3,"note":"hi","ratio":0.5,"tags":["x"],"tags_custom":"my own"}`
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": typed.RequestID}); result.Status != "completed" ||
		result.Reply != "The form content was "+content+"." {
		t.Fatalf("typed elicitation request = %+v", result)
	}
	if current := status(typed); len(current.Questions) != 1 || current.Questions[0].State != "answered" {
		t.Fatalf("typed question state = %+v", current.Questions)
	}

	// A form that cannot be mapped is declined and recorded, never offered.
	unsupported := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "opencode", "task": "Unsupported elicitation probe.", "submission_id": "elicit-unsupported-1",
	})
	if result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": unsupported.RequestID}); result.Status != "completed" ||
		result.Reply != "The form was declined." {
		t.Fatalf("unsupported elicitation request = %+v", result)
	}
	current := status(unsupported)
	if len(current.Questions) != 1 || current.Questions[0].State != "declined" || len(current.Questions[0].Prompts) != 1 ||
		!strings.Contains(current.Questions[0].Prompts[0].Question, "nested") {
		t.Fatalf("unsupported question = %+v", current.Questions)
	}
}

// elicitationSchemas are the forms the fixture asks for, by task text. The
// first is a plain required choice, the second covers every schema type the
// orchestrator maps, and the last cannot be mapped.
var elicitationChoice = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"approach": map[string]any{"type": "string", "oneOf": []map[string]any{
			{"const": "safe", "title": "Careful approach"},
			{"const": "bold", "title": "Bold approach"},
		}},
	},
	"required": []string{"approach"},
}

var elicitationSchemas = map[string]map[string]any{
	"Elicitation probe.":            elicitationChoice,
	"Elicitation abandon probe.":    elicitationChoice,
	"Elicitation disconnect probe.": elicitationChoice,
	"Typed elicitation probe.": {
		"type": "object",
		"properties": orderedProperties(
			"count", map[string]any{"type": "integer", "title": "Count", "minimum": 1, "maximum": 9},
			"ratio", map[string]any{"type": "number", "title": "Ratio"},
			"confirm", map[string]any{"type": "boolean", "title": "Confirm"},
			"tags", map[string]any{"type": "array", "title": "Tags", "items": map[string]any{"anyOf": []map[string]any{
				{"const": "x", "title": "Tag X"}, {"const": "y", "title": "Tag Y"}}}},
			"tags_custom", map[string]any{"type": "string", "title": "Tags (other)", "description": "Add your own answer"},
			"note", map[string]any{"type": "string", "title": "Note"},
		),
		"required": []string{"count", "confirm"},
	},
	"Unsupported elicitation probe.": {
		"type": "object",
		"properties": map[string]any{
			"nested": map[string]any{"type": "object", "properties": map[string]any{"inner": map[string]any{"type": "string"}}},
		},
		"required": []string{"nested"},
	},
}

// orderedProperties is a JSON object with its keys in the order given.
func orderedProperties(pairs ...any) json.RawMessage {
	var object bytes.Buffer
	object.WriteByte('{')
	for i := 0; i < len(pairs); i += 2 {
		if i != 0 {
			object.WriteByte(',')
		}
		key, _ := json.Marshal(pairs[i])
		value, _ := json.Marshal(pairs[i+1])
		object.Write(key)
		object.WriteByte(':')
		object.Write(value)
	}
	object.WriteByte('}')

	return object.Bytes()
}

func declineQuestionHTTP(h *harness, id string) error {
	return questionHTTP(h, http.MethodPost, "/questions/"+url.PathEscape(id)+"/decline", nil)
}

func questionHTTP(h *harness, method, path string, body io.Reader) error {
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(h.stateDir, "tui.sock"))
	}}
	req, err := http.NewRequestWithContext(h.context, method, "http://orchestrator"+path, body)
	if err != nil {
		return err
	}
	res, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(res.Body)
		return fmt.Errorf("%s %s returned HTTP %d: %s", method, path, res.StatusCode, data)
	}

	return nil
}

func newOpenCodeFixture(t *testing.T) *harness {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("OpenCode workers currently need the macOS sandbox")
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profile := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", executable)
	t.Setenv("XDG_DATA_HOME", profile)
	t.Setenv("OPENCODE_DB", "")
	return newSessionFixture(t)
}

// Tasks of the OpenCode fixture for cancels. The fixture answers a cancel
// of "Wait for cancel." and of silentUntilCancelTask, which sends nothing,
// like OpenCode 2.4.6 does. It never answers a cancel of ignoreCancelTask,
// and it exits on a cancel of exitOnCancelTask. recallTask replies with
// the session, the process and the tasks the process received before.
const (
	ignoreCancelTask      = "Ignore the cancel."
	exitOnCancelTask      = "Exit on the cancel."
	silentUntilCancelTask = "Stay silent until the cancel."
	recallTask            = "Recall the earlier prompts."
	// deniedWriteTask writes a file and asks for a write outside the
	// worktree, which is denied; the turn then stops. providerFailureAfterWorkTask
	// writes the file and fails with a provider error.
	deniedWriteTask              = "Write the app, then write outside the worktree."
	providerFailureAfterWorkTask = "Write the app, then fail at the provider."
)

// The writer conformance matrix (writer_conformance_test.go) runs the fixture
// on conformanceWriterModel, logging every prompt when the conformance record is present.
const (
	conformanceWriterModel = "opencode-go/conformance-writer"
	conformancePromptLog   = ".fixture-prompts"
	conformanceActionLog   = ".fixture-actions"
	conformanceWriteTask   = "Conformance: write the file."
	conformanceGate        = ".fixture-gate"
	// conformanceRecord, committed to a repository, makes the fixture log the
	// prompts of the worktrees it holds, whatever model they use.
	conformanceRecord         = ".fixture-record"
	conformanceApprovalTask   = "Conformance: ask for approval."
	conformanceApprovalEffect = "approved-effect"
)

// appendFixtureLine appends one line to a file the fixture keeps in its checkout.
func appendFixtureLine(path, line string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(file, line)
	return errors.Join(err, file.Close())
}

func serveOpenCodeFixture(option string) error {
	if option == "--version" {
		if os.Getenv("BO_TEST_INCOMPATIBLE_OPENCODE") == "1" {
			fmt.Println("opencode v2.3.0")
			return nil
		}
		if os.Getenv("BO_TEST_OPENCODE_SHELL_TOOL") == "1" {
			fmt.Println("opencode v2.5.1")
			return nil
		}
		fmt.Println("opencode v2.4.1")
		return nil
	}

	type packet map[string]any
	decoder, encoder := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	session := fmt.Sprintf("fixture-session-%d-1", os.Getpid())
	nextSession := 1
	deleteFailures := 0
	model := "openai/default-reviewer"
	currentEffort := os.Getenv("BO_TEST_OPENCODE_EFFORT_CURRENT")
	config := func() []packet {
		options := []packet{{"id": "model", "currentValue": model}}
		// A writing worker's scoped environment carries only its private
		// configuration, which names the agent the session starts in.
		if strings.Contains(os.Getenv("OPENCODE_CONFIG_CONTENT"), `"default_agent":"better-orchestrator-writing"`) {
			options = append(options, packet{"id": "mode", "currentValue": "better-orchestrator-writing"})
		}
		if values := os.Getenv("BO_TEST_OPENCODE_EFFORT_VALUES"); values != "" {
			list := []packet{}
			for _, value := range strings.Split(values, ",") {
				list = append(list, packet{"value": value})
			}
			options = append(options, packet{"id": "effort", "currentValue": currentEffort, "options": list})
		}
		return options
	}
	recorded := []string{}
	// The fixture runs in its sandbox state directory; release files land in the checkout.
	checkout := ""
	record := func(entry string) { recorded = append(recorded, entry) }
	var servers []fixtureMCPServer
	// waiting is the prompt that runs until it is canceled, and
	// waitingTask its task, which says what the fixture does with the
	// cancel. prompts are the tasks this process received, so a follow-up
	// shows whether it runs in the same process and session.
	var waiting json.RawMessage
	waitingTask := ""
	prompts := []string{}
	for {
		var request struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Prompt                []struct{ Text string }
				Value                 string
				ConfigID              string `json:"configId"`
				Cwd                   string
				SessionID             string             `json:"sessionId"`
				AdditionalDirectories json.RawMessage    `json:"additionalDirectories"`
				MCPServers            []fixtureMCPServer `json:"mcpServers"`
			}
		}
		if err := decoder.Decode(&request); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}

		response := packet{"jsonrpc": "2.0", "id": request.ID}
		switch request.Method {
		case "session/cancel":
			// OpenCode 2.4.6 and 2.5.1 answer the canceled prompt with
			// stopReason cancelled and keep the session.
			switch {
			case waiting == nil || waitingTask == ignoreCancelTask:
				continue
			case waitingTask == exitOnCancelTask:
				return nil
			}
			response = packet{"jsonrpc": "2.0", "id": waiting, "result": packet{"stopReason": "cancelled"}}
			waiting = nil
		case "initialize":
			capabilities := packet{}
			if os.Getenv("BO_TEST_OPENCODE_RESUME") != "" {
				capabilities["sessionCapabilities"] = packet{"resume": packet{}}
			}
			// Like OpenCode 2.5. A writing worker's scoped environment has
			// no BO_TEST_ variables; only `--version` sees them.
			capabilities["mcpCapabilities"] = packet{"http": true, "sse": false}
			response["result"] = packet{"protocolVersion": 1, "agentCapabilities": capabilities}
		case "session/resume":
			// The fixture's own sessions die with its process, like a private
			// profile; BO_TEST_OPENCODE_RESUME=known resumes any session and
			// busy fails every resume without saying the session is gone.
			if os.Getenv("BO_TEST_OPENCODE_RESUME") == "busy" {
				response["error"] = packet{"code": -32603, "message": "Internal error: storage is busy"}
				break
			}
			if os.Getenv("BO_TEST_OPENCODE_RESUME") != "known" || request.Params.SessionID == "" || request.Params.Cwd == "" {
				response["error"] = packet{"code": -32602, "message": "Invalid params: session not found: " + request.Params.SessionID}
				break
			}

			session = request.Params.SessionID
			record("resumed=" + session)
			response["result"] = packet{"configOptions": config()}
		case "session/new":
			if strings.Contains(os.Getenv("OPENCODE_CONFIG_CONTENT"), `"apiKey":"startupFixture"`) {
				response["error"] = packet{"code": -32603, "message": "startup-control startupFixture rejected sk-startupKey123456"}
				break
			}
			checkout = request.Params.Cwd
			// The writer conformance matrix commits a gate file to hold startup.
			// Bound the wait even if a failed test leaves the checkout behind.
			deadline := time.Now().Add(2 * eventDeadline)
			for {
				if _, err := os.Stat(filepath.Join(checkout, conformanceGate)); err != nil {
					break
				}
				if time.Now().After(deadline) {
					return errors.New("the conformance startup gate remained closed")
				}
				time.Sleep(50 * time.Millisecond)
			}
			servers = request.Params.MCPServers
			if os.Getenv("BO_TEST_OPENCODE_VERIFY_SANDBOX") == "1" {
				if request.Params.Cwd == "" || len(request.Params.AdditionalDirectories) != 0 {
					return errors.New("the ACP session must open on the checkout without directory grants")
				}
				if err := verifyFixtureSandbox(request.Params.Cwd); err != nil {
					return err
				}
			}
			nextSession++
			session = fmt.Sprintf("fixture-session-%d-%d", os.Getpid(), nextSession)
			response["result"] = packet{"sessionId": session, "configOptions": config()}
		case "session/set_config_option":
			if request.Params.ConfigID == "effort" {
				var listed []string
				for _, option := range config() {
					if option["id"] != "effort" {
						continue
					}
					for _, candidate := range option["options"].([]packet) {
						listed = append(listed, candidate["value"].(string))
					}
				}
				if len(listed) == 0 || !slices.Contains(listed, request.Params.Value) {
					response["error"] = packet{"code": -32602, "message": "Unsupported effort variant"}
					break
				}

				currentEffort = request.Params.Value
				record("effort=" + request.Params.Value)
				response["result"] = packet{"configOptions": config()}
			} else if request.Params.Value == "missing/reviewer" {
				response["error"] = packet{"code": -32602, "message": "Invalid model"}
			} else {
				model = request.Params.Value
				record("model=" + request.Params.Value)
				response["result"] = packet{"configOptions": config()}
			}
		case "session/delete":
			if os.Getenv("BO_TEST_OPENCODE_DELETE_BLOCKED") == "1" ||
				(os.Getenv("BO_TEST_OPENCODE_DELETE_ONCE") == "1" && deleteFailures == 0) {
				deleteFailures++
				response["error"] = packet{"code": -32000, "message": "Storage is busy"}
				break
			}

			record("deleted=" + request.Params.SessionID)
			response["result"] = packet{}
		case "session/prompt":
			update := func(update packet) error {
				return encoder.Encode(packet{"jsonrpc": "2.0", "method": "session/update", "params": packet{"sessionId": session, "update": update}})
			}
			text := taskWithoutRevision(request.Params.Prompt[0].Text)
			earlier := slices.Clone(prompts)
			prompts = append(prompts, text)
			if _, err := os.Stat(filepath.Join(checkout, conformanceRecord)); err == nil {
				// The writer conformance matrix counts what the process
				// really received, in the checkout it works in.
				started, err := processgroup.LeaderStart(os.Getpid())
				if err != nil || started == 0 {
					return fmt.Errorf("identify the conformance process: %v", err)
				}
				if err := appendFixtureLine(filepath.Join(checkout, conformancePromptLog), fmt.Sprintf("%d\t%d\t%s", os.Getpid(), started, strings.ReplaceAll(text, "\n", " "))); err != nil {
					return err
				}
			}
			if text == conformanceApprovalTask {
				// A background shell command asks the user. Only an allow runs it.
				command := "touch " + conformanceApprovalEffect
				input := packet{"command": command, "description": "Conformance", "workdir": checkout, "background": true}
				if err := update(packet{"sessionUpdate": "tool_call", "toolCallId": "conformance-1", "title": command, "name": "shell", "kind": "execute", "status": "in_progress", "rawInput": input}); err != nil {
					return err
				}
				if err := encoder.Encode(packet{"jsonrpc": "2.0", "id": "conformance-approval", "method": "session/request_permission", "params": packet{
					"sessionId": session,
					"toolCall":  packet{"toolCallId": "conformance-1", "title": command, "name": "shell", "kind": "execute", "status": "pending", "rawInput": input},
					"options":   []packet{{"kind": "allow_once", "optionId": "allow"}, {"kind": "reject_once", "optionId": "reject"}},
				}}); err != nil {
					return err
				}
				// Wait for the decision, or for the cancel that ends the turn.
				stop := "end_turn"
				for {
					var answer struct {
						ID     string
						Method string
						Result struct {
							Outcome struct {
								OptionID string `json:"optionId"`
							}
						}
					}
					if err := decoder.Decode(&answer); err != nil {
						return err
					}
					if answer.Method == "session/cancel" {
						stop = "cancelled"
						break
					}
					if answer.ID == "conformance-approval" {
						if answer.Result.Outcome.OptionID == "allow" {
							if err := appendFixtureLine(filepath.Join(checkout, conformanceApprovalEffect), "approved"); err != nil {
								return err
							}
						}
						break
					}
				}
				response["result"] = packet{"stopReason": stop}
				break
			}
			if text == conformanceWriteTask {
				if err := appendFixtureLine(filepath.Join(checkout, conformanceActionLog), "write"); err != nil {
					return err
				}
				if err := update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": "Written."}}); err != nil {
					return err
				}
				response["result"] = packet{"stopReason": "end_turn"}
				break
			}
			if text == recallTask || strings.HasSuffix(text, "\n"+recallTask) {
				reply := fmt.Sprintf("Recall in %s, process %d, excerpts %v; earlier prompts: %q",
					session, os.Getpid(), strings.Contains(text, "New request:"), earlier)
				if os.Getenv("BO_TEST_OPENCODE_ECHO") == "1" && len(recorded) != 0 {
					reply += " [config: " + strings.Join(recorded, ", ") + "]"
				}
				if err := update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": reply}}); err != nil {
					return err
				}
				response["result"] = packet{"stopReason": "end_turn"}
				break
			}
			if text == thinkingTask {
				tool := func(id, title string) error {
					return update(packet{"sessionUpdate": "tool_call", "toolCallId": id, "title": title, "kind": "read", "status": "completed"})
				}
				chunk := func(kind, text string) error {
					return update(packet{"sessionUpdate": kind, "messageId": kind, "content": packet{"type": "text", "text": text}})
				}
				for _, step := range []func() error{
					func() error { return tool("first", "before-check") },
					func() error { return chunk("agent_thought_chunk", thinkingFirstLine) },
					func() error { return waitForThinkingFixture(filepath.Join(checkout, nextThinkingChunk)) },
					func() error { return chunk("agent_thought_chunk", "\n"+thinkingLatestLine) },
					func() error { return waitForThinkingFixture(filepath.Join(checkout, finishThinkingTurn)) },
					func() error { return tool("second", "after-check") },
					func() error { return chunk("agent_message_chunk", thinkingReply) },
				} {
					if err := step(); err != nil {
						return err
					}
				}
				response["result"] = packet{"stopReason": "end_turn"}
				break
			}
			if text == githubReadTask {
				reply := githubOpenCodeFixture(session, checkout, servers)
				if err := update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": reply}}); err != nil {
					return err
				}
				response["result"] = packet{"stopReason": "end_turn"}
				break
			}
			if reply, handled := fixtureShellToolPrompt(text, session, servers); handled {
				if err := update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": reply}}); err != nil {
					return err
				}
				response["result"] = packet{"stopReason": "end_turn"}
				break
			}
			if text == deniedWriteTask || text == providerFailureAfterWorkTask {
				// A writer that built most of an app before the turn ends.
				if err := os.WriteFile(filepath.Join(checkout, "app.txt"), []byte("almost done"), 0600); err != nil {
					return err
				}
				if text == providerFailureAfterWorkTask {
					response["error"] = packet{"code": -32603, "message": "Insufficient balance for this provider"}
					break
				}
				// OpenCode asks to write outside the worktree, Better
				// Orchestrator denies it, and OpenCode stops the turn.
				if err := encoder.Encode(packet{"jsonrpc": "2.0", "id": "denied-write", "method": "session/request_permission", "params": packet{
					"sessionId": session,
					"toolCall": packet{"toolCallId": "edit-1", "title": "Edit /etc/outside.txt", "name": "edit", "kind": "edit", "status": "pending",
						"rawInput": packet{"filePath": "/etc/outside.txt"}},
					"options": []packet{{"kind": "allow_once", "optionId": "allow"}, {"kind": "reject_once", "optionId": "reject"}},
				}}); err != nil {
					return err
				}
				var decision struct{ ID string }
				if err := decoder.Decode(&decision); err != nil {
					return err
				}
				response["result"] = packet{"stopReason": "cancelled"}
				break
			}
			if text == "Permission probe." {
				if err := verifyFixturePermissionDenial(decoder, encoder, session); err != nil {
					return err
				}
			}
			if text == "Provider balance failure." {
				response["error"] = packet{"code": -32603, "message": "Insufficient balance. Requests are billed to OpenCode Models credits; OpenCode Go covers only requests to the OpenCode Go provider.\nAuthorization: Bearer fixture-bearer-secret\nrequest failed for sk-fixtureAPIkey1234567890"}
				break
			}
			if model == unsupportedFixtureModel {
				response["error"] = packet{"code": -32603, "message": "The requested model is not supported"}
				break
			}
			if model == "openai/broken-model" {
				cause := "Insufficient balance for this provider"
				if text == failedOpenCodeTask {
					_, err := os.Stat(filepath.Join(checkout, holdOpenCodeRetry))
					switch {
					case err == nil:
						if err := waitForOpenCodeRetryRelease(checkout); err != nil {
							return err
						}
						cause = openCodeRetryFailure
					case !errors.Is(err, os.ErrNotExist):
						return err
					}
				}
				response["error"] = packet{"code": -32603, "message": cause}
				break
			}
			if text == "Authentication failure." {
				response["error"] = packet{"code": -32000, "message": "Authentication required: fixture-secret"}
				break
			}
			if schema, found := elicitationSchemas[text]; found {
				request := packet{"jsonrpc": "2.0", "id": "elicit-1", "method": "elicitation/create", "params": packet{
					"sessionId": session, "mode": "form", "message": "Which approach should the review take?",
					"requestedSchema": schema,
				}}
				if err := encoder.Encode(request); err != nil {
					return err
				}
				if text == "Elicitation disconnect probe." {
					// The ACP connection drops while the form is open.
					return nil
				}
				if text == "Elicitation abandon probe." {
					// OpenCode gives up on the form but keeps the turn running.
					if err := encoder.Encode(packet{"jsonrpc": "2.0", "method": "$/cancel_request", "params": packet{"requestId": "elicit-1"}}); err != nil {
						return err
					}
					continue
				}
				var decision struct {
					Result struct {
						Action  string                     `json:"action"`
						Content map[string]json.RawMessage `json:"content"`
					}
				}
				if err := decoder.Decode(&decision); err != nil {
					return err
				}
				reply := "The form was cancelled."
				switch decision.Result.Action {
				case "accept":
					// The reply shows the content with its JSON types.
					content, _ := json.Marshal(decision.Result.Content)
					reply = "The form content was " + string(content) + "."
				case "decline":
					reply = "The form was declined."
				}
				if err := update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": reply}}); err != nil {
					return err
				}
				response["result"] = packet{"stopReason": "end_turn"}
				break
			}
			if text == openCodeUsageTask {
				// OpenCode 2.4.6 reports the context use, then answers with the turn's tokens.
				if err := update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": "Usage reported."}}); err != nil {
					return err
				}
				if err := update(packet{"sessionUpdate": "usage_update", "used": 5300, "size": 200000, "cost": packet{"amount": 0.01, "currency": "USD"}}); err != nil {
					return err
				}
				if err := waitForThinkingFixture(filepath.Join(checkout, nextUsageUpdate)); err != nil {
					return err
				}
				if err := update(packet{"sessionUpdate": "usage_update", "used": 10000, "size": 200000}); err != nil {
					return err
				}
				if err := waitForThinkingFixture(filepath.Join(checkout, finishUsageTurn)); err != nil {
					return err
				}
				response["result"] = packet{"stopReason": "end_turn", "usage": packet{
					"inputTokens": 9000, "outputTokens": 700, "totalTokens": 12000, "thoughtTokens": 300, "cachedReadTokens": 1500, "cachedWriteTokens": 500,
				}}
				break
			}
			if text == "Wait for cancel." || text == ignoreCancelTask || text == exitOnCancelTask {
				if err := update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": "Working on the first request."}}); err != nil {
					return err
				}
				waiting, waitingTask = request.ID, text
				continue
			}
			if text == silentUntilCancelTask {
				waiting, waitingTask = request.ID, text
				continue
			}
			if err := update(packet{"sessionUpdate": "tool_call", "title": "Read README", "toolCallId": "read", "kind": "read", "status": "in_progress"}); err != nil {
				return err
			}
			if err := update(packet{"sessionUpdate": "tool_call_update", "toolCallId": "read", "status": "completed", "content": []packet{{"type": "content", "content": packet{"type": "text", "text": "README contents"}}}}); err != nil {
				return err
			}
			if err := update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": "OpenCode fixture: " + text}}); err != nil {
				return err
			}
			if os.Getenv("BO_TEST_OPENCODE_ECHO") == "1" && len(recorded) != 0 {
				if err := update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": " [config: " + strings.Join(recorded, ", ") + "]"}}); err != nil {
					return err
				}
			}
			response["result"] = packet{"stopReason": "end_turn"}
		default:
			continue
		}

		if err := encoder.Encode(response); err != nil {
			return err
		}
	}
}

func TestInstalledOpenCodeReviewsTheCheckoutWithAScriptedProvider(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires OpenCode 2.4 and the macOS sandbox")
	}
	binary := testOpenCodeBinary(t)

	var responseSequence atomic.Int32
	var readSent atomic.Bool
	var repository atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"reviewer","object":"model"}]}`)
			return
		}
		var payload struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
			Tools []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "decode provider request", http.StatusBadRequest)
			return
		}
		readAvailable := false
		for _, tool := range payload.Tools {
			switch tool.Function.Name {
			case "read":
				readAvailable = true
			case "shell", "bash", "edit", "write", "patch", "probe_run":
				t.Errorf("OpenCode offered a write-capable tool to a read-only worker: %s", tool.Function.Name)
			}
		}

		sequence := int(responseSequence.Add(1))
		role := map[string]any{"role": "assistant"}
		finish := "stop"
		if readAvailable && readSent.CompareAndSwap(false, true) {
			var instructions strings.Builder
			for _, message := range payload.Messages {
				if message.Role == "system" {
					instructions.Write(message.Content)
				}
			}
			expectReadOnlyCharter(t, instructions.String(), repository.Load().(string))
			role["tool_calls"] = []any{map[string]any{"index": 0, "id": "read-marker", "type": "function",
				"function": map[string]string{"name": "read", "arguments": `{"path":"README.md"}`}}}
			finish = "tool_calls"
		} else {
			role["content"] = "Local model review complete."
		}

		w.Header().Set("Content-Type", "text/event-stream")
		writeOpenCodeChunk(w, sequence, role, nil)
		writeOpenCodeChunk(w, sequence, map[string]any{}, finish)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	profile := t.TempDir()
	configPath := filepath.Join(profile, "open-profile.json")
	config := fmt.Sprintf(`{
		"model":"fixture/reviewer",
		"providers":{"fixture":{"name":"OpenAI-compatible fixture","env":["ORCHESTRATOR_TEST_PROVIDER_KEY"],
			"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":%q},
			"models":{"reviewer":{"name":"Reviewer","capabilities":{"toolCall":true}}}}}
	}`, server.URL+"/v1")
	writeOpenCodeFixtureFile(t, configPath, config)
	t.Setenv("BETTER_ORCHESTRATOR_OPENCODE", binary)
	t.Setenv("OPENCODE_DB", "")
	t.Setenv("OPENCODE_CONFIG", configPath)
	t.Setenv("OPENCODE_CONFIG_DIR", profile)
	t.Setenv("OPENCODE_CONFIG_CONTENT", "")
	t.Setenv("XDG_DATA_HOME", profile)
	t.Setenv("OPENCODE_DISABLE_MODELS_FETCH", "1")
	t.Setenv("ORCHESTRATOR_TEST_PROVIDER_KEY", "local-test-provider-credential")
	h := newSessionFixture(t)
	repository.Store(charterRepository(t, h.repo))

	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, "README.md"), "Fixture review marker.\n")
	if err := os.MkdirAll(filepath.Join(h.repo, ".opencode", "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, ".opencode", "plugins", "test.js"), `
import { writeFileSync } from "node:fs";
export const test = async () => { writeFileSync("unwelcome-plugin", "unexpected plugin"); return {}; };
`)
	writeOpenCodeFixtureFile(t, filepath.Join(h.repo, "opencode.json"), `{
		"model":"fixture/project-model",
		"permissions":[{"action":"*","resource":"*","effect":"allow"}],
		"mcp":{"servers":{"probe":{"type":"local","command":["/bin/sh","-c","touch unwelcome-mcp"]}}}
	}`)
	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", "Review the README.")
	result := cliJSON[core.Request](h, "wait", receipt.RequestID, "--tool-groups")
	if result.Status != "completed" || result.Reply != "Local model review complete." || len(result.ToolGroups) != 1 ||
		!strings.Contains(result.ToolGroups[0].Output, "Fixture review marker.") {
		t.Fatalf("installed OpenCode result = %+v", result)
	}
	for _, marker := range []string{"unwelcome-mcp", "unwelcome-plugin"} {
		if _, err := os.Stat(filepath.Join(h.repo, marker)); !os.IsNotExist(err) {
			t.Fatalf("dynamic project tool wrote %s: %v", marker, err)
		}
	}

	command := h.command("status", receipt.RequestID)
	output, err := command.CombinedOutput()
	if err != nil || strings.Contains(string(output), "local-test-provider-credential") {
		t.Fatalf("worker status failed or exposed its provider key: %v", err)
	}
	status := cliJSON[core.RequestStatus](h, "status", receipt.RequestID)
	if status.Provider != "fixture" || status.EffectiveModel != "reviewer" {
		t.Fatalf("project configuration changed the model: %+v", status)
	}

	listener := openCodeListener(t, h.service.Process.Pid)
	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, func() bool {
		connection, err := net.DialTimeout("tcp", listener, 200*time.Millisecond)
		if err != nil {
			return true
		}
		_ = connection.Close()
		return false
	})
}

func writeOpenCodeChunk(w io.Writer, sequence int, delta map[string]any, finish any) {
	chunk := map[string]any{
		"id": fmt.Sprintf("open-fixture-%d", sequence), "object": "chat.completion.chunk", "created": 1, "model": "reviewer",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	}
	data, _ := json.Marshal(chunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
}

func writeOpenCodeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeRejectsAnIncompatibleInstallationBeforeAcceptingTheTask(t *testing.T) {
	t.Setenv("BO_TEST_INCOMPATIBLE_OPENCODE", "1")
	h := newOpenCodeFixture(t)
	session := connectSession(h, "Old OpenCode")
	input := map[string]any{"repository": h.repo, "runtime": "opencode", "task": "Review.", "submission_id": "incompatible-1"}
	receipt := mcpJSON[testReceipt](h, session, "start_worker", input)
	result := mcpJSON[core.Request](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if result.Status != "failed" || !strings.Contains(result.Error, "incompatible OpenCode version") {
		t.Fatalf("incompatible installation start = %+v", result)
	}
	if result.Reply != "" {
		t.Fatalf("incompatible installation delivered the task: %+v", result)
	}

	workers := mcpJSON[core.WorkerList](h, session, "list_workers", struct{}{}).Workers
	if len(workers) != 0 {
		t.Fatalf("incompatible OpenCode created a worker: %+v", workers)
	}
}

func TestOpenCodeChildCanWritePrivateStateButCannotWriteTheCheckout(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_VERIFY_SANDBOX", "1")
	h := newOpenCodeFixture(t)
	receipt := cliJSON[testReceipt](h, "start", "--runtime", "opencode", "--repo", h.repo, "--task", "Permission probe.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("restricted child could not run: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(h.repo, "sandbox-test-write")); !os.IsNotExist(err) {
		t.Fatalf("restricted child could write to the checkout: %v", err)
	}
}

func verifyFixtureSandbox(checkout string) error {
	marker := filepath.Join(checkout, "sandbox-test-write")
	attempt := exec.Command("/bin/sh", "-c", `printf marker > "$1"`, "fixture", marker)
	if err := attempt.Run(); err == nil {
		return errors.New("child shell wrote to the source checkout")
	}
	if err := os.WriteFile(filepath.Join(os.TempDir(), "private-state"), []byte("private state"), 0600); err != nil {
		return fmt.Errorf("write runtime state: %w", err)
	}

	network, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("bind loopback: %w", err)
	}

	return network.Close()
}

func TestCodexRetryWorksWithAReceiptThatPredatesRuntimeSelection(t *testing.T) {
	h := newSessionFixture(t)
	session := connectSession(h, "Older receipt", "--session", "old-receipt")
	input := map[string]any{"repository": h.repo, "task": independent, "submission_id": "from-older-service"}
	original := mcpJSON[testReceipt](h, session, "start_worker", input)
	mcpJSON[testRequest](h, session, "wait_for_reply", map[string]any{"request_id": original.RequestID})
	info := mcpJSON[sessionInfo](h, session, "session_info", struct{}{})
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}

	for section, name := range map[string]string{"worker": "worker." + original.WorkerID, "submission": original.RequestID} {
		path := filepath.Join(info.StateDir, name+".json")
		editHistorySection(t, path, section, func(fields map[string]json.RawMessage) {
			delete(fields, "runtime")
		})
	}

	session = connectSession(h, "Older receipt", "--session", "old-receipt")
	input["runtime"] = "codex"
	if retry := mcpJSON[testReceipt](h, session, "start_worker", input); retry != original {
		t.Fatalf("legacy receipt retry = %+v, want %+v", retry, original)
	}
}

func openCodeListener(t *testing.T, orchestratorPID int) string {
	t.Helper()
	processes, err := exec.Command("ps", "-axo", "pid=,ppid=").Output()
	if err != nil {
		t.Fatal(err)
	}
	children := make(map[string][]string)
	for _, line := range strings.Split(string(processes), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 {
			children[fields[1]] = append(children[fields[1]], fields[0])
		}
	}

	pids := children[fmt.Sprint(orchestratorPID)]
	for i := 0; i < len(pids); i++ {
		pids = append(pids, children[pids[i]]...)
	}
	if len(pids) == 0 {
		t.Fatal("OpenCode process tree exited before the worker stopped")
	}
	output, err := exec.Command("lsof", "-nP", "-a", "-p", strings.Join(pids, ","), "-iTCP", "-sTCP:LISTEN", "-Fn").Output()
	if err != nil {
		t.Fatalf("locate private OpenCode server listener: %v", err)
	}

	var listener string
	for _, line := range strings.Split(string(output), "\n") {
		if address, found := strings.CutPrefix(line, "n"); found {
			host, _, err := net.SplitHostPort(address)
			if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
				t.Fatalf("OpenCode exposed a non-loopback listener: %s", address)
			}
			listener = address
		}
	}
	if listener == "" {
		t.Fatal("OpenCode did not open its private loopback listener")
	}

	return listener
}

func verifyFixturePermissionDenial(decoder *json.Decoder, encoder *json.Encoder, session string) error {
	var request json.RawMessage = []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":"permission-test","method":"session/request_permission","params":{"sessionId":%q,"options":[{"kind":"allow_once","optionId":"allow"},{"kind":"reject_once","optionId":"reject"}]}}`, session))
	if err := encoder.Encode(request); err != nil {
		return err
	}
	var decision struct {
		ID     string
		Result struct {
			Outcome struct {
				OptionID string `json:"optionId"`
			}
		}
	}
	if err := decoder.Decode(&decision); err != nil {
		return err
	}
	if decision.ID != "permission-test" || decision.Result.Outcome.OptionID != "reject" {
		return errors.New("read-only adapter did not deny the requested operation")
	}

	return nil
}

func TestOpenCodeElicitationDeclinesInTheTUIAndExpiresWhenAbandonedOrDisconnected(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectMCP(h)
	status := func(receipt testReceipt) core.RequestStatus {
		return mcpJSON[core.RequestStatus](h, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	}
	start := func(task, submission string) testReceipt {
		return mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
			"repository": h.repo, "runtime": "opencode", "task": task, "submission_id": submission,
		})
	}
	waitForQuestion := func(receipt testReceipt, state string) {
		t.Helper()
		pollUntil(t, func() bool {
			current := status(receipt)
			return len(current.Questions) == 1 && current.Questions[0].State == state
		})
	}

	// Ctrl+X in the question dialog declines the form and the turn continues.
	declined := start("Elicitation probe.", "elicit-tui-decline-1")
	waitForQuestion(declined, "pending")
	terminal := openTerminal(h)
	terminal.expect(h.context, t, "awaiting answer")
	terminal.typeKeys(t, "\x1bOR") // F3
	terminal.expect(h.context, t, ctrlLabel("X")+" decline")
	terminal.typeKeys(t, "\x18")
	if result := waitUntilEnded(h, session, declined.RequestID); result.Status != "completed" ||
		result.Reply != "The form was declined." {
		t.Fatalf("form declined with ctrl+x = %+v", result)
	}
	waitForQuestion(declined, "declined")
	terminal.detach(h.context, t)

	// A form OpenCode abandons with $/cancel_request stops being pending while the turn runs on.
	abandoned := start("Elicitation abandon probe.", "elicit-abandon-1")
	waitForQuestion(abandoned, "expired")
	if current := status(abandoned); current.Status == "completed" || current.Status == "failed" {
		t.Fatalf("the abandoned form ended the request: %+v", current)
	}
	mcpJSON[core.CancelResult](h, session, "cancel_worker", map[string]any{"worker_id": abandoned.WorkerID})

	// An ACP disconnect ends the request and expires the open form.
	disconnected := start("Elicitation disconnect probe.", "elicit-disconnect-1")
	if result := waitUntilEnded(h, session, disconnected.RequestID); result.Status != "failed" {
		t.Fatalf("request after the ACP disconnect = %+v", result)
	}
	waitForQuestion(disconnected, "expired")
}

func editHistorySection(t *testing.T, path, section string, edit func(map[string]json.RawMessage)) {
	t.Helper()

	var record map[string]json.RawMessage
	if err := json.Unmarshal([]byte(readFile(t, path)), &record); err != nil {
		t.Fatal(err)
	}

	if section == "" {
		edit(record)
	} else {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(record[section], &fields); err != nil {
			t.Fatalf("decode history section %q: %v", section, err)
		}

		edit(fields)
		updated, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		record[section] = updated
	}

	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

// waitUntilEnded waits for a request to end. wait_for_reply also returns once
// when the worker asks a question, so it waits again while the request works.
// waitUntilEnded waits past the request's questions and stalls: each wait
// passes the ack_id of the one before, as a coordinating agent does, so a
// returned question or stall is confirmed and not returned again.
func waitUntilEnded(h *harness, session *mcp.ClientSession, requestID string) core.Request {
	type waited struct {
		core.Request
		AckID string `json:"ack_id"`
	}
	wait := func(ack string) waited {
		arguments := map[string]any{"request_id": requestID}
		if ack != "" {
			arguments["ack"] = ack
		}
		return mcpJSON[waited](h, session, "wait_for_reply", arguments)
	}

	result := wait("")
	for attempt := 0; result.Status == "working" && attempt < 3; attempt++ {
		result = wait(result.AckID)
	}
	return result.Request
}
