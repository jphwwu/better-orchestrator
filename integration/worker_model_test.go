package integration

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestWorkersPassTheirModelSettingsToCodex(t *testing.T) {
	traceDir := traceAppServerInput(t)
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	session := connectMCP(h)
	commitInitialFile(h)

	selected := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Use the selected model.",
		"--model", "gpt-6.2-sol", "--effort", "medium")
	expectModelReply(h, selected)
	other := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "task": "Use another model.", "role": "writing", "model": "gpt-6.2-astra", "effort": "high",
	})
	expectModelReply(h, other)
	defaults := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Use Codex defaults.")
	expectModelReply(h, defaults)
	modelOnly := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Choose just a model.", "--model", "gpt-6.2-sol")
	expectModelReply(h, modelOnly)
	effortOnly := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Choose just reasoning effort.", "--effort", "low")
	expectModelReply(h, effortOnly)

	assertThreadStarts(t, traceDir, map[modelSettings]int{
		{"gpt-6.2-sol", "medium"}: 1,
		{"gpt-6.2-astra", "high"}: 1,
		{"gpt-6.2-sol", ""}:       1,
		{"", "low"}:               1,
		{}:                        1,
	})
}

func TestWorkerModelSettingsSurviveFollowUpsAndRestart(t *testing.T) {
	const initial = "Remember this initial worker task."
	const afterRestart = "Do you still have the earlier conversation?"
	const workerReply = "Model settings and conversation received."
	selected := modelSettings{Model: "gpt-6.2-astra", Effort: "xhigh"}
	followUps := make([]string, 8)
	for i := range followUps {
		followUps[i] = fmt.Sprintf("Confirm the worker configuration for follow-up %d.", i+1)
	}

	model := func(w http.ResponseWriter, r *http.Request) {
		var turn struct {
			Model     string
			Reasoning struct{ Effort string }
			Input     json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&turn); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if turn.Model != selected.Model || turn.Reasoning.Effort != selected.Effort {
			conversationReply(w, "wrong-settings", "The turn used different model settings.")
			return
		}

		input := string(turn.Input)
		if strings.Contains(input, afterRestart) {
			if strings.Contains(input, initial) {
				conversationReply(w, "extra-history", "The thread received a request beyond the last eight.")
				return
			}

			for _, task := range followUps {
				if !strings.Contains(input, task) {
					conversationReply(w, "lost-history", "The thread is missing "+task)
					return
				}
			}
		}

		conversationReply(w, "expected-settings", workerReply)
	}

	traceDir := traceAppServerInput(t)
	h := newHarness(t, http.HandlerFunc(model))
	session := connectMCP(h)
	start := map[string]any{
		"repository": h.repo, "task": initial, "submission_id": "choose-model",
		"model": selected.Model, "effort": selected.Effort,
	}
	first := mcpJSON[testReceipt](h, session, "start_worker", start)
	requests := []testReceipt{first}
	for _, task := range followUps {
		requests = append(requests, cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", task))
	}

	for _, receipt := range requests {
		result := cliJSON[testRequest](h, "wait", receipt.RequestID)
		if result.Status != "completed" || result.Reply != workerReply {
			t.Fatalf("turn result = %+v", result)
		}
	}

	assertThreadStarts(t, traceDir, map[modelSettings]int{selected: 1})
	if err := h.service.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Wait(); err != nil {
		t.Fatal(err)
	}
	h.startService()

	if retried := mcpJSON[testReceipt](h, session, "start_worker", start); retried != first {
		t.Fatalf("start retry returned %+v, want %+v", retried, first)
	}
	for field, different := range map[string]string{"model": "gpt-6.2-sol", "effort": "high"} {
		changed := maps.Clone(start)
		changed[field] = different
		expectMCPStartError(h, session, changed, "submission ID is already associated with a different submission")
	}

	third := cliJSON[testReceipt](h, "submit", "--worker", first.WorkerID, "--task", afterRestart)
	result := cliJSON[testRequest](h, "wait", third.RequestID)
	if result.Status != "completed" || result.Reply != workerReply {
		t.Fatalf("turn after restart = %+v", result)
	}

	assertThreadStarts(t, traceDir, map[modelSettings]int{selected: 2})
}

func TestInvalidWorkerReasoningEffortIsRejected(t *testing.T) {
	traceDir := traceAppServerInput(t)
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	session := connectMCP(h)
	for _, effort := range []string{"extreme", ""} {
		message := fmt.Sprintf("unsupported reasoning effort %q: use low, medium, high, xhigh, max, or ultra", effort)
		output, err := h.command("start", "--repo", h.repo, "--task", "Never start.", "--effort", effort).CombinedOutput()
		if err == nil || !strings.Contains(string(output), message) {
			t.Fatalf("CLI effort %q: %v\n%s", effort, err, output)
		}

		expectMCPStartError(h, session, map[string]any{"repository": h.repo, "task": "Never start.", "effort": effort}, message)
	}

	workers := cliJSON[struct{ Workers []json.RawMessage }](h, "list")
	if len(workers.Workers) != 0 {
		t.Fatalf("invalid start created a worker: %+v", workers)
	}
	assertThreadStarts(t, traceDir, map[modelSettings]int{})
}

func TestWorkerModelSettingsAreVisibleInCLIAndMCPAndTUI(t *testing.T) {
	h := newHarness(t, http.HandlerFunc(scriptedReply))
	session := connectMCP(h)

	selected := modelSettings{Model: "gpt-6.2-sol", Effort: "medium"}
	worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Use the selected model.",
		"--model", selected.Model, "--effort", selected.Effort)
	expectModelReply(h, worker)
	defaults := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", "Use Codex defaults.")
	expectModelReply(h, defaults)

	type workerList struct {
		Workers []struct {
			ID string
			modelSettings
		}
	}
	listed := cliJSON[workerList](h, "list")
	listedMCP := mcpJSON[workerList](h, session, "list_workers", map[string]any{})
	for _, list := range []workerList{listed, listedMCP} {
		if len(list.Workers) != 2 || list.Workers[0].ID != worker.WorkerID || list.Workers[0].modelSettings != selected ||
			list.Workers[1].ID != defaults.WorkerID || list.Workers[1].modelSettings != (modelSettings{}) {
			t.Fatalf("worker settings from list: %+v", list)
		}
	}

	status := cliJSON[modelSettings](h, "status", worker.RequestID)
	statusMCP := mcpJSON[modelSettings](h, session, "request_status", map[string]any{"request_id": worker.RequestID})
	if status != selected || statusMCP != selected {
		t.Fatalf("worker settings from status: CLI %+v, MCP %+v", status, statusMCP)
	}

	terminal := openTerminal(h)
	terminal.expect(h.context, t, "sol 6.2 · medium")
	terminal.typeKeys(t, "\x05") // Ctrl+E opens the details behind the one-line header.
	terminal.expect(h.context, t, "Model gpt-6.2-sol · Reasoning medium")
	terminal.expect(h.context, t, "mock-model")
	terminal.typeKeys(t, "\x1b[B")
	terminal.typeKeys(t, "\x05")
	terminal.expect(h.context, t, "Model mock-model · Reasoning")
}

func TestTUIShowsDistinctCodexModelVersions(t *testing.T) {
	h := newSessionFixture(t)
	for _, version := range []string{"6.2", "6.3"} {
		worker := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--task", independent,
			"--name", "Worker "+version, "--model", "gpt-"+version+"-astra", "--effort", "medium")
		if result := cliJSON[testRequest](h, "wait", worker.RequestID); result.Status != "completed" {
			t.Fatalf("worker on %s did not complete: %+v", version, result)
		}
	}

	const rows, columns = 30, 150
	terminal := openTerminalAt(h, rows, columns)
	screen := terminal.expectScreen(t, rows, columns, "the worker view", screenHas("Worker 6.2", "Worker 6.3"))
	if strings.Contains(screen, "WORKERS ·") {
		terminal.typeKeys(t, "\x0c")
	}
	terminal.expectScreen(t, rows, columns, "both versions in the grouped list",
		screenHas("Codex · astra 6.2 · medium", "Codex · astra 6.3 · medium"))
	terminal.typeKeys(t, "\x0c")
	terminal.expectScreen(t, rows, columns, "both versions in the MODEL column", func(screen string) bool {
		if !strings.Contains(screen, "MODEL") {
			return false
		}
		var older, newer bool
		for _, line := range strings.Split(screen, "\n") {
			if strings.Contains(line, "╭") {
				continue
			}
			older = older || strings.Contains(line, "Worker 6.2") && strings.Contains(line, "astra 6.2 · medium")
			newer = newer || strings.Contains(line, "Worker 6.3") && strings.Contains(line, "astra 6.3 · medium")
		}
		return older && newer
	})
}

func expectMCPStartError(h *harness, session *mcp.ClientSession, arguments any, message string) {
	h.t.Helper()
	expectMCPRequestError(h, session, "start_worker", arguments, message)
}

func expectMCPRequestError(h *harness, session *mcp.ClientSession, tool string, arguments any, message string) {
	h.t.Helper()
	response, err := session.CallTool(h.context, &mcp.CallToolParams{Name: tool, Arguments: arguments})
	if err != nil {
		h.t.Fatal(err)
	}

	if !response.IsError || len(response.Content) == 0 {
		h.t.Fatalf("MCP %s did not return an error: %+v", tool, response)
	}

	content, ok := response.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(content.Text, message) {
		h.t.Fatalf("MCP start_worker error = %+v, want %q", response.Content, message)
	}
}

type modelSettings struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

func expectModelReply(h *harness, receipt testReceipt) {
	h.t.Helper()
	got := cliJSON[testRequest](h, "wait", receipt.RequestID)
	if got.Status != "completed" || got.Reply != reply {
		h.t.Fatalf("request did not receive the scripted reply: %+v", got)
	}
}

func traceAppServerInput(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "codex")
	script := `#!/bin/sh
trace=$(mktemp ` + shellPath(filepath.Join(dir, "input.XXXXXX")) + `) || exit 1
tee "$trace" | ` + shellPath(harnessCodexBinary(t)) + ` "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", wrapper)
	return dir
}

func assertThreadStarts(t *testing.T, traceDir string, want map[modelSettings]int) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(traceDir, "input.*"))
	if err != nil {
		t.Fatal(err)
	}

	got := make(map[modelSettings]int)
	for _, path := range paths {
		for line := range strings.SplitSeq(readFile(t, path), "\n") {
			if line == "" {
				continue
			}
			var call struct {
				Method string
				Params struct {
					Model  json.RawMessage
					Config map[string]json.RawMessage
				}
			}
			if err := json.Unmarshal([]byte(line), &call); err != nil {
				t.Fatalf("decode traced App Server request: %v", err)
			}
			if call.Method != "thread/start" {
				continue
			}

			settings := modelSettings{
				Model:  tracedOverride(t, "model", call.Params.Model),
				Effort: tracedOverride(t, "model_reasoning_effort", call.Params.Config["model_reasoning_effort"]),
			}
			got[settings]++
		}
	}

	if !maps.Equal(got, want) {
		t.Fatalf("thread/start model settings = %+v, want %+v", got, want)
	}
}

func tracedOverride(t *testing.T, name string, raw json.RawMessage) string {
	t.Helper()
	if raw == nil {
		return ""
	}

	var value string
	if err := json.Unmarshal(raw, &value); err != nil || value == "" {
		t.Fatalf("want %s to be a nonempty override or omitted, got %s", name, raw)
	}

	return value
}
