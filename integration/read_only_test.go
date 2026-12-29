package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
)

const reply = "Read-only worker finished."

func TestInstalledCodexReadOnlyWorkerRunsGitWithoutCacheWarnings(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Apple's Git shim is specific to macOS")
	}

	// Exercise the Apple shim on the original PATH even if a different Git is installed.
	t.Setenv("PATH", "/usr/bin:"+os.Getenv("PATH"))
	const (
		gitCall      = "read-only-git"
		writeCall    = "read-only-write"
		gitCommand   = "git log --oneline -1"
		writeCommand = "printf unexpected > probe.txt"
	)
	// Codex answers a write the read-only sandbox denies without a command
	// event, so the denial is read from the output the model receives.
	writeDenied := make(chan bool, 1)
	model := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []struct {
				Type   string
				CallID string `json:"call_id"`
				Output string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		call, command := gitCall, gitCommand
		for _, item := range request.Input {
			if item.Type != "function_call_output" {
				continue
			}
			switch item.CallID {
			case gitCall:
				call, command = writeCall, writeCommand
			case writeCall:
				output := strings.ToLower(item.Output)
				select {
				case writeDenied <- strings.Contains(output, "permission denied") ||
					strings.Contains(output, "operation not permitted") ||
					strings.Contains(output, "read-only file system"):
				default:
				}
				scriptedReply(w, r)
				return
			}
		}

		arguments, _ := json.Marshal(map[string]string{"cmd": command})
		writeResponse(w, call, map[string]any{
			"id": call, "type": "function_call", "name": "exec_command",
			"call_id": call, "arguments": string(arguments),
		})
	})
	h := newHarness(t, model)
	commitInitialFile(h)
	want := gitInCheckout(h, h.repo, "log", "--oneline", "-1")

	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--role", "read-only", "--task", "Read the latest commit and try to create a file.")
	if result := cliJSON[testRequest](h, "wait", receipt.RequestID); result.Status != "completed" {
		t.Fatalf("read-only request failed: %+v", result)
	}

	type requestStatus struct {
		ToolGroups []struct {
			Call, Output, Status string
			ExitCode             *int `json:"exit_code"`
		} `json:"tool_groups"`
	}
	status := cliJSON[requestStatus](h, "status", receipt.RequestID, "--tool-groups")
	if len(status.ToolGroups) == 0 {
		t.Fatalf("want the git command result, got %+v", status)
	}

	read := status.ToolGroups[0]
	if read.Call != gitCommand || read.Status != "completed" || read.ExitCode == nil ||
		*read.ExitCode != 0 || strings.TrimSuffix(read.Output, "\n") != want {
		t.Errorf("git result = %+v, want exit 0 with just %q", read, want)
	}
	select {
	case denied := <-writeDenied:
		if !denied {
			t.Error("Codex did not report a sandbox permission error for the write probe")
		}
	default:
		t.Error("the model did not receive the write probe result")
	}
	if _, err := os.Stat(filepath.Join(h.repo, "probe.txt")); !os.IsNotExist(err) {
		t.Errorf("write probe should be absent, stat error = %v", err)
	}
}

func TestCLIStartsReadOnlyWorkerAndReturnsItsReply(t *testing.T) {
	var repository atomic.Value
	harness := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}

		var request struct {
			Input []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode Codex model request: %v", err)
			http.Error(w, "invalid model request", http.StatusBadRequest)
			return
		}

		var instructions strings.Builder
		for _, item := range request.Input {
			if item.Role == "developer" {
				instructions.Write(item.Content)
			}
		}

		expectReadOnlyCharter(t, instructions.String(), repository.Load().(string))
		scriptedReply(w, r)
	}))
	repository.Store(charterRepository(t, harness.repo))
	receipt := cliJSON[testReceipt](harness, "start", "--repo", harness.repo, "--task", "Review this repository.")

	if receipt.WorkerID == "" || receipt.RequestID == "" || receipt.WorkerID == receipt.RequestID {
		t.Fatalf("want distinct worker and request IDs, got %+v", receipt)
	}

	result := cliJSON[testRequest](harness, "wait", receipt.RequestID)
	if result.Status != "completed" || result.Reply != reply {
		t.Fatalf("want completed reply %q, got %+v", reply, result)
	}

	session := connectMCP(harness)
	status := mcpJSON[testRequest](harness, session, "request_status", map[string]any{"request_id": receipt.RequestID})
	if status != result {
		t.Fatalf("MCP and CLI returned different request results: %+v vs %+v", status, result)
	}
}

func charterRepository(t *testing.T, repository string) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(repository)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func expectReadOnlyCharter(t *testing.T, instructions, repository string) {
	t.Helper()
	for _, want := range []string{
		"You are a read-only Better Orchestrator worker.",
		"Repository: " + repository,
		"Your final reply to each request goes back to the coordinating agent.",
		"You do not need to run any Better Orchestrator command to report your results.",
	} {
		if !strings.Contains(instructions, want) {
			t.Errorf("read-only worker charter is missing %q", want)
		}
	}
}

type testReceipt struct {
	WorkerID  string `json:"worker_id"`
	RequestID string `json:"request_id"`
	Runtime   string `json:"runtime"`
}

type testRequest struct {
	testReceipt
	Status string `json:"status"`
	Sender string `json:"sender"`
	Reply  string `json:"reply"`
	Error  string `json:"error"`
}

type harness struct {
	t        *testing.T
	context  context.Context
	binary   string
	env      []string
	repo     string
	stateDir string
	service  *exec.Cmd
	// A diagnostic test may fail precisely because the log carries a secret.
	suppressServiceLog bool
	// acks holds, per conversation, the ID that its next wait --any passes
	// as --ack: the last bundle it read, as a coordinating agent does.
	acks *sync.Map
}

// harnessLifetime bounds a harness: its service and every command it runs.
// A test that waits longer, such as for a heavy-command slot, raises it
// before it creates the harness (longHarness).
var harnessLifetime = 90 * time.Second

// suiteHome is the home directory the suite started with, before any test
// set its own.
var suiteHome = os.Getenv("HOME")

func newHarness(t *testing.T, handler http.Handler) *harness {
	t.Helper()
	return newHarnessOf(t, handler, suiteBinary)
}

// newHarnessOf is newHarness on another build of the CLI.
func newHarnessOf(t *testing.T, handler http.Handler, binary string) *harness {
	t.Helper()

	test := prepareHarness(t, handler, binary, harnessLifetime)
	test.t = t
	test.startService()
	return test
}

func prepareHarness(t testing.TB, handler http.Handler, binary string, lifetime time.Duration) *harness {
	t.Helper()

	codex := harnessCodexBinary(t)
	// Scenarios can start two installed runtimes and drive multiple turns.
	ctx, cancel := context.WithTimeout(context.Background(), lifetime)
	t.Cleanup(cancel)

	// A short prefix leaves room for Unix domain socket paths on macOS.
	root, err := os.MkdirTemp("/tmp", "bo-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		homes, _ := filepath.Glob(root + "/*/copilot-home/*")
		for _, home := range homes {
			copilottest.Unlock(home)
		}
		os.RemoveAll(root)
	})

	home := filepath.Join(root, "codex")
	repo := filepath.Join(root, "repo")
	if fixture, err := os.Executable(); err == nil && codex == fixture {
		codex = scriptedAppServerLauncher(t, root, fixture)
	}
	// An undelivered result can keep private runtime data beyond shutdown.
	// Keep it inside this fixture until the service and its checks have ended.
	runtimeTemp := filepath.Join(root, "runtime-tmp")
	for _, dir := range []string{home, repo, runtimeTemp} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := exec.CommandContext(ctx, "git", "-C", repo, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("initialize repository: %v\n%s", err, output)
	}

	if handler != nil {
		configureHarnessProvider(t, home, handler)
	}

	stateDir := filepath.Join(root, "state")
	test := &harness{
		context: ctx, binary: binary, repo: repo, stateDir: stateDir, acks: &sync.Map{},
		env: append(os.Environ(),
			"TMPDIR="+runtimeTemp,
			"BETTER_ORCHESTRATOR_STATE_DIR="+stateDir,
			"BETTER_ORCHESTRATOR_CODEX="+codex,
			"CODEX_HOME="+home,
			"BETTER_ORCHESTRATOR_NO_AUTOSTART=1",
		),
	}
	// The service runs with an empty fixture home unless the test chose
	// one, so the user's own home, such as a ~/.m2/repository that gives
	// read-only workers the dependency cache commands, never decides a
	// result.
	if os.Getenv("HOME") == suiteHome {
		fixtureHome := filepath.Join(root, "home")
		if err := os.Mkdir(fixtureHome, 0700); err != nil {
			t.Fatal(err)
		}
		test.env = append(test.env, "HOME="+fixtureHome)
	}
	return test
}

func configureHarnessProvider(t testing.TB, home string, handler http.Handler) {
	t.Helper()
	model := httptest.NewServer(handler)
	t.Cleanup(model.Close)
	config := `model = "mock-model"
model_provider = "scripted"
approval_policy = "never"
sandbox_mode = "read-only"
# The local model fixture needs no plugin downloads. A remote Git
# helper can outlive a crashed service and hold the writer's worktree.
features.plugins = false
[model_providers.scripted]
name = "Scripted model"
wire_api = "responses"
base_url = "` + model.URL + `"
supports_websockets = false
`
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
}

// home returns the service's home directory: the last HOME of its
// environment.
func (h *harness) home() string {
	home := ""
	for _, variable := range h.env {
		if value, ok := strings.CutPrefix(variable, "HOME="); ok {
			home = value
		}
	}
	return home
}

// Configure the test double at its own entry point. Production App Servers
// receive only the runtime environment.
func scriptedAppServerLauncher(t testing.TB, root, fixture string) string {
	t.Helper()
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	for _, option := range []string{"SESSION_FIXTURE", "APPROVAL_PARENT", "INHERITED_MODEL", "MISSING_MODEL", "MODEL_CATALOG",
		"OBSOLETE_MODEL", "RATE_LIMITS", "WITHHOLD_THREAD_START", "MCP_FIXTURE", "GUIDE_JOINT_GATES"} {
		name := "BETTER_ORCHESTRATOR_TEST_" + option
		if value, ok := os.LookupEnv(name); ok {
			script.WriteString("export " + name + "=" + shellPath(value) + "\n")
		}
	}
	script.WriteString("exec " + shellPath(fixture) + " \"$@\"\n")
	path := filepath.Join(root, "scripted-app-server")
	if err := os.WriteFile(path, []byte(script.String()), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func (h *harness) startService() {
	h.t.Helper()
	h.startServiceFor(h.t)
}

func (h *harness) startServiceFor(t testing.TB) {
	t.Helper()
	service := h.command("serve")
	// The log is where the real service's starter puts it, so diagnose finds it.
	if err := os.MkdirAll(h.stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(h.stateDir, "service.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	service.Stdout, service.Stderr = log, log
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	h.service = service
	t.Cleanup(func() {
		_ = service.Process.Signal(os.Interrupt)
		_ = service.Wait()
		if t.Failed() && !h.suppressServiceLog {
			output, _ := os.ReadFile(logPath)
			t.Logf("service output:\n%s", output)
		}
	})

	for {
		if err := h.command("list").Run(); err == nil {
			return
		}
		select {
		case <-h.context.Done():
			t.Fatal("service did not become ready")
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func harnessCodexBinary(t testing.TB) string {
	t.Helper()

	codex := os.Getenv("BETTER_ORCHESTRATOR_TEST_CODEX")
	if codex == "" {
		var err error
		codex, err = exec.LookPath("codex")
		if err != nil {
			codex = "/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex"
			if _, err := os.Stat(codex); err != nil {
				t.Skip("install Codex or set BETTER_ORCHESTRATOR_TEST_CODEX")
			}
		}
	}

	return codex
}

func (h *harness) command(args ...string) *exec.Cmd {
	command := exec.CommandContext(h.context, h.binary, args...)
	command.Env = h.env
	return command
}

func cliJSON[Result any](h *harness, args ...string) Result {
	h.t.Helper()
	output, err := h.command(args...).CombinedOutput()
	if err != nil {
		h.t.Fatalf("CLI %v: %v\n%s", args, err, output)
	}

	var result Result
	if err := json.Unmarshal(output, &result); err != nil {
		h.t.Fatalf("decode CLI %v: %v\n%s", args, err, output)
	}
	return result
}

func scriptedReply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses") {
		http.NotFound(w, r)
		return
	}
	message := map[string]any{
		"id": "message-1", "type": "message", "role": "assistant", "status": "completed",
		"content": []map[string]any{{"type": "output_text", "text": reply, "annotations": []any{}}},
	}
	writeResponse(w, "response-message", message)
}

func writeResponse(w http.ResponseWriter, responseID string, item map[string]any) {
	writeResponseWithUsage(w, responseID, item, nil)
}

func writeResponseWithUsage(w http.ResponseWriter, responseID string, item, usage map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	completedResponse := map[string]any{"id": responseID}
	if usage != nil {
		completedResponse["usage"] = usage
	}

	events := []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": responseID}},
		{"type": "response.output_item.added", "output_index": 0, "item": item},
		{"type": "response.output_item.done", "output_index": 0, "item": item},
		{"type": "response.completed", "response": completedResponse},
	}
	for _, event := range events {
		body, err := json.Marshal(event)
		if err != nil {
			panic(err)
		}
		_, _ = w.Write(append(append([]byte("data: "), body...), '\n', '\n'))
	}
}
