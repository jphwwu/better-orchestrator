package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/sandbox/sandboxtest"
)

// fixtureMCPServer is an MCP server the OpenCode fixture received with its
// session.
type fixtureMCPServer struct {
	Type, Name, URL string
	Headers         []struct{ Name, Value string }
}

// shellToolBatchTask and shellToolExitTask make the OpenCode fixture call
// the shell tool like OpenCode 2.5: three calls of one step at once, or one
// call during which the fixture exits.
const (
	shellToolBatchTask = "Shell tool batch."
	shellToolExitTask  = "Shell tool exit."
	shellToolExitFile  = "finished-after-exit.txt"
)

// fixtureShellToolPrompt plays the shell tool tasks: the reply lists each
// call's result as "id isError: text".
func fixtureShellToolPrompt(task, session string, servers []fixtureMCPServer) (string, bool) {
	if task != shellToolBatchTask && task != shellToolExitTask {
		return "", false
	}
	if len(servers) != 1 || servers[0].Type != "http" || servers[0].Name != "better_orchestrator" || len(servers[0].Headers) != 1 {
		return fmt.Sprintf("no shell tool: %+v", servers), true
	}
	call := func(command string) string {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
			"name": "shell", "arguments": map[string]string{"command": command}, "_meta": map[string]string{"ai.opencode/sessionID": session},
		}})
		request, _ := http.NewRequest(http.MethodPost, servers[0].URL, bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(servers[0].Headers[0].Name, servers[0].Headers[0].Value)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return "request failed: " + err.Error()
		}
		defer response.Body.Close()
		var answer struct {
			Result struct {
				Content []struct{ Text string }
				IsError bool `json:"isError"`
			}
			Error *struct{ Message string }
		}
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || answer.Error != nil || len(answer.Result.Content) != 1 {
			return fmt.Sprintf("bad answer: %v %+v", err, answer.Error)
		}
		return fmt.Sprintf("%v: %s", answer.Result.IsError, answer.Result.Content[0].Text)
	}

	if task == shellToolExitTask {
		go call(gatedCommand("started.txt", shellToolExitFile))
		time.Sleep(500 * time.Millisecond)
		os.Exit(3)
	}
	commands := []string{"echo built", "kustomize-missing-command build", "git switch -c other"}
	results := make([]string, len(commands))
	var wait sync.WaitGroup
	for index, command := range commands {
		wait.Add(1)
		go func() {
			defer wait.Done()
			results[index] = fmt.Sprintf("call %d %s", index+1, call(command))
		}()
	}
	wait.Wait()
	return strings.Join(results, "\n"), true
}

// An OpenCode that calls the shell tool gets three calls of one step back
// at once: the host sandbox's results with their exit codes, and the Git
// broker's refusal with its reason. The turn goes on without a follow-up
// prompt and without an approval.
func TestOpenCodeFixtureGetsAStepsResultsFromTheShellTool(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_SHELL_TOOL", "1")
	h := newOpenCodeFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--model", followUpModel, "--ask-approvals", "--task", shellToolBatchTask)
	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || len(status.Approvals) != 0 {
		t.Fatalf("want a completed request without approvals, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
	for _, want := range []string{
		"call 1 false: built\n", "exit code 0.]", "call 2 false: ", "exit code 127.]", "call 3 true: The Git broker declined `git switch`",
	} {
		if !strings.Contains(status.Reply, want) {
			t.Errorf("the reply lacks %q:\n%s", want, status.Reply)
		}
	}
}

// OpenCode exiting while Better Orchestrator runs a command for it stops
// the command; the request fails with a message and nothing hangs.
func TestOpenCodeFixtureExitingStopsTheShellToolsCommand(t *testing.T) {
	t.Setenv("BO_TEST_OPENCODE_SHELL_TOOL", "1")
	h := newOpenCodeFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--model", followUpModel, "--ask-approvals", "--task", shellToolExitTask)
	checkout := filepath.Join(h.stateDir, "worktrees", receipt.WorkerID)
	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "failed" || status.Error == "" {
		t.Fatalf("want a failed request with a message, got %s (%s)", status.Status, status.Error)
	}
	if _, err := os.Stat(filepath.Join(checkout, "started.txt")); err != nil {
		t.Fatalf("the command did not start: %v (%s)", err, status.Error)
	}
	expectProcessEnded(t, checkout, "command.pid")
	if _, err := os.Stat(filepath.Join(checkout, shellToolExitFile)); !os.IsNotExist(err) {
		t.Fatalf("the command went on after OpenCode exited: %v", err)
	}
}

// shellToolName is the name OpenCode 2.5 gives Better Orchestrator's shell
// tool: the MCP server, then the tool.
const shellToolName = "better_orchestrator_shell"

// openCodeTools is a model step that calls several tools at once.
func openCodeTools(calls ...map[string]any) map[string]any {
	var toolCalls []any
	for index, call := range calls {
		single := call["tool_calls"].([]any)[0].(map[string]any)
		single["index"] = index
		toolCalls = append(toolCalls, single)
	}
	return map[string]any{"tool_calls": toolCalls}
}

// shellToolCall is a call of the shell tool.
func shellToolCall(id, command string) map[string]any {
	return openCodeTool(id, shellToolName, map[string]string{"command": command, "description": "Step " + id})
}

// A step of three calls in which Better Orchestrator runs two in the host
// sandbox, one succeeding and one with exit code 127, ends with all three
// results: no sibling is interrupted and the turn goes on without a
// follow-up prompt. A Git commit through the broker comes back the same
// way and lands on the worker's branch.
func TestInstalledOpenCodeGetsTheResultsOfCommandsItDidNotRunAsTheCallsOwn(t *testing.T) {
	var mu sync.Mutex
	var final openCodeModelRequest
	var reports, requests int
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool(shellToolName) {
			return map[string]any{"content": "fixture"}
		}
		mu.Lock()
		defer mu.Unlock()
		requests++
		if request.hasUserText("Better Orchestrator tool output") {
			reports++
		}
		switch {
		case !request.hasResult("ok"):
			return openCodeTools(
				shellToolCall("ok", "echo built"),
				shellToolCall("missing", "kustomize-missing-command build"),
				openCodeTool("write", "write", map[string]string{"path": "note.txt", "content": "note\n"}),
			)
		case !request.hasResult("commit"):
			return shellToolCall("commit", "git add note.txt && git commit -m 'Add note'")
		}
		final = request
		return map[string]any{"content": "Checked."}
	})
	setWorkerIdentity(t)
	h := newSessionFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "Check the build.")
	status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID)
	if status.Status != "completed" || status.Reply != "Checked." || len(status.Approvals) != 0 {
		t.Fatalf("want a completed turn without approvals, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}

	mu.Lock()
	defer mu.Unlock()
	for id, want := range map[string]string{
		"ok": "exit code 0.", "missing": "exit code 127.", "write": "created file", "commit": "add note",
	} {
		if !final.resultContains(id, want) {
			t.Errorf("the result of %q lacks %q: %+v", id, want, final.Messages)
		}
		if final.resultContains(id, "interrupted") || final.resultContains(id, "declined") {
			t.Errorf("%q was interrupted or declined", id)
		}
	}
	if !final.resultContains("ok", "built") {
		t.Error("the output of a command is missing from its result")
	}
	if reports != 0 || requests != 3 {
		t.Errorf("the provider received %d requests and %d follow-up prompts, want 3 and none", requests, reports)
	}
	checkout := waitForWritingCheckout(h, receipt.WorkerID).Path
	if log := gitInCheckout(h, checkout, "log", "-1", "--format=%s"); log != "Add note" {
		t.Errorf("the worker's branch ends with %q", log)
	}
	expectNoShellToolSecret(t, runtimeDirectory(t, final))
}

// A Git write the broker declines stays a refusal with its reason, and the
// step goes on: its sibling keeps its result.
func TestInstalledOpenCodeKeepsTheSiblingOfADeclinedGitWrite(t *testing.T) {
	var mu sync.Mutex
	var final openCodeModelRequest
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool(shellToolName) {
			return map[string]any{"content": "fixture"}
		}
		mu.Lock()
		defer mu.Unlock()
		if !request.hasResult("switch") {
			return openCodeTools(
				shellToolCall("switch", "git switch -c other && git commit --allow-empty -m change"),
				shellToolCall("status", "git status --short"),
			)
		}
		final = request
		return map[string]any{"content": "Done."}
	})
	h := newSessionFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--role", "writing", "--ask-approvals", "--task", "Switch.")
	if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "completed" || len(status.Approvals) != 0 {
		t.Fatalf("want a completed turn without approvals, got %s with %+v (%s)", status.Status, status.Approvals, status.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if !final.resultContains("switch", "git broker declined") || !final.resultContains("status", "exit code 0.") {
		t.Fatalf("results: %+v", final.Messages)
	}
}

// A read-only worker's dependency cache command comes back as the call's
// own result too.
func TestInstalledOpenCodeGetsAReadOnlyCacheCommandsResultAsTheCallsOwn(t *testing.T) {
	home := filepath.Join(sandboxtest.HostTempDir(t), "home")
	caches := sandboxtest.NewDependencyCaches(t, home)
	var mu sync.Mutex
	var final openCodeModelRequest
	var reports int
	configureWritingOpenCode(t, func(request openCodeModelRequest) map[string]any {
		if !request.hasTool(shellToolName) {
			return map[string]any{"content": "fixture"}
		}
		mu.Lock()
		defer mu.Unlock()
		if request.hasUserText("Better Orchestrator tool output") {
			reports++
		}
		if !request.hasResult("list") {
			return openCodeTools(
				shellToolCall("list", "unzip -l "+caches.Jar),
				shellToolCall("other", "ls"),
			)
		}
		final = request
		return map[string]any{"content": "Listed."}
	})
	t.Setenv("HOME", home)
	h := newSessionFixture(t)
	commitInitialFile(h)

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "opencode", "--task", "List the jar.")
	if status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID); status.Status != "completed" || status.Reply != "Listed." {
		t.Fatalf("want a completed turn, got %s (%s)", status.Status, status.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if !final.resultContains("list", strings.ToLower("com/example/Fixture.class")) || !final.resultContains("other", "refused") || reports != 0 {
		t.Fatalf("results %+v, %d follow-up prompts", final.Messages, reports)
	}
	// A read-only worker's OpenCode database lives in its profile.
	expectNoShellToolSecret(t, runtimeDirectory(t, final), os.Getenv("XDG_DATA_HOME"))
}

// runtimeDirectory is the worker's runtime directory, which OpenCode names
// in the system prompt as the place for temporary files.
func runtimeDirectory(t *testing.T, request openCodeModelRequest) string {
	t.Helper()
	for _, message := range request.Messages {
		if found := regexp.MustCompile(`/private/[^ ]*/better-orchestrator-opencode-[0-9]+`).Find(message.Content); found != nil {
			return string(found)
		}
	}
	t.Fatalf("the system prompt names no runtime directory: %s", request.Messages[0].Content)
	return ""
}

// shellToolSecret matches the shell tool's address and bearer token as
// OpenCode would write them if it kept the MCP server's configuration.
var shellToolSecret = regexp.MustCompile(`http://127\.0\.0\.1:[0-9]+/mcp|Bearer [A-Za-z0-9_-]{43}`)

// expectNoShellToolSecret fails if a file below the directories holds the
// shell tool's address or token. It first checks that it finds one in a
// file written for the purpose.
func expectNoShellToolSecret(t *testing.T, directories ...string) {
	t.Helper()
	control := t.TempDir()
	if err := os.WriteFile(filepath.Join(control, "config.json"), []byte(`{"headers":{"Authorization":"Bearer `+strings.Repeat("a", 43)+`"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if found := shellToolSecretFiles(t, control); len(found) != 1 {
		t.Fatalf("the scan missed a planted token: %v", found)
	}
	scanned := 0
	for _, directory := range directories {
		if found := shellToolSecretFiles(t, directory); len(found) != 0 {
			t.Errorf("the shell tool's address or token is stored in %v", found)
		}
		scanned++
	}
	if scanned == 0 {
		t.Fatal("no directory scanned")
	}
}

func shellToolSecretFiles(t *testing.T, directory string) []string {
	t.Helper()
	var found []string
	files := 0
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil
		}
		files++
		if data, err := os.ReadFile(path); err == nil && shellToolSecret.Match(data) {
			found = append(found, path)
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Fatalf("scan %s: %d files, %v", directory, files, err)
	}
	return found
}
