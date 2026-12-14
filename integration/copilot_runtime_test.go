package integration

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// copilotRefusal is what a normal build answers for the Copilot runtime: the
// answer for any runtime it does not have.
const copilotRefusal = `unsupported worker runtime "copilot"`

// copilotOffers are the ways a help page, a schema or a report could offer
// the runtime. "Copilot" alone stays: it names the provider and the quota.
var copilotOffers = []string{"--runtime copilot", "runtime copilot", "claude-code, copilot", "claude-code or copilot", "opencode or copilot", `"copilot"`, "copilot cli worker", "copilot --acp"}

// recordingCopilot puts a copilot on PATH that records every call and
// answers nothing, and clears BETTER_ORCHESTRATOR_COPILOT. It returns the
// file of the calls.
func recordingCopilot(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	calls := filepath.Join(directory, "calls")
	script := "#!/bin/sh\necho \"$@\" >> " + shellPath(calls) + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(directory, "copilot"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BETTER_ORCHESTRATOR_COPILOT", "")
	return calls
}

func copilotCalls(t *testing.T, calls string) string {
	t.Helper()
	data, err := os.ReadFile(calls)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// mcpRefusal calls a tool that must fail and returns its message.
func mcpRefusal(h *harness, session *mcp.ClientSession, name string, arguments any) string {
	h.t.Helper()
	response, err := session.CallTool(h.context, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		return err.Error()
	}
	if !response.IsError {
		h.t.Fatalf("MCP %s accepted the Copilot runtime", name)
	}
	return mcpText(response)
}

// A normal build has no Copilot runtime: every way to name it refuses it
// with one message, nothing lists or offers it, and no Copilot CLI runs.
func TestNormalBuildRefusesTheCopilotRuntimeAndNeverRunsCopilot(t *testing.T) {
	calls := recordingCopilot(t)
	h := newOpenCodeFixture(t)
	shared := connectMCP(h)
	private := connectSession(h, "Copilot gate")

	refusals := map[string]string{}
	for _, args := range [][]string{
		{"start", "--repo", h.repo, "--runtime", "copilot", "--task", "Read."},
		{"profile", "save", "copilot-reader", "--runtime", "copilot"},
		{"capabilities", "--runtime", "copilot"},
		{"models", "--runtime", "copilot"},
	} {
		_, stderr, err := cliOutput(h, args...)
		if err == nil {
			t.Errorf("CLI %v accepted the Copilot runtime", args)
		}
		refusals["CLI "+strings.Join(args[:2], " ")] = stderr
	}
	verify := true
	for name, arguments := range map[string]map[string]any{
		"start_worker":         {"repository": h.repo, "runtime": "copilot", "task": "Read."},
		"preview_worker_start": {"runtime": "copilot"},
		"save_worker_profile":  {"name": "copilot-reader", "runtime": "copilot"},
		"reviewer":             {"role": "writing", "repository": h.repo, "reviewer": map[string]any{"runtime": "copilot"}},
		"verifier": {"role": "writing", "repository": h.repo, "reviewer": map[string]any{
			"runtime": "codex", "verify_findings": verify, "verifier": map[string]any{"runtime": "copilot"},
		}},
	} {
		tool := name
		if name == "reviewer" || name == "verifier" {
			tool = "preview_worker_start"
		}
		refusals["MCP "+name] = mcpRefusal(h, private, tool, arguments)
	}
	running := mcpJSON[testReceipt](h, private, "start_worker", map[string]any{"repository": h.repo, "runtime": "opencode", "task": "Wait for cancel."})
	pollUntil(t, func() bool {
		return mcpJSON[core.RequestStatus](h, private, "request_status", map[string]any{"request_id": running.RequestID}).Reply != ""
	})
	refusals["MCP restart_request"] = mcpRefusal(h, private, "restart_request", map[string]any{"request_id": running.RequestID, "runtime": "copilot"})
	mcpJSON[core.CancelResult](h, private, "cancel_worker", map[string]any{"worker_id": running.WorkerID})

	for surface, message := range refusals {
		if strings.HasPrefix(surface, "CLI capabilities") || strings.HasPrefix(surface, "CLI models") {
			if !strings.Contains(message, "copilot") {
				t.Errorf("%s refused with %q", surface, message)
			}
			continue
		}
		if !strings.Contains(message, copilotRefusal) {
			t.Errorf("%s refused with %q, want %q", surface, message, copilotRefusal)
		}
	}

	// Nothing lists or offers the runtime.
	listed := map[string]string{}
	for name, tool := range map[string]string{"runtime_capabilities": "runtime_capabilities", "list_models": "list_models"} {
		data, _ := json.Marshal(mcpJSON[map[string]any](h, shared, tool, map[string]any{}))
		listed[name] = string(data)
	}
	tools, err := shared.ListTools(h.context, nil)
	if err != nil {
		t.Fatal(err)
	}
	schemas, _ := json.Marshal(tools.Tools)
	listed["MCP schemas"] = string(schemas)
	for _, page := range []string{"help", "start", "profile", "capabilities", "models", "submit", "doctor"} {
		args := []string{"help", page}
		if page == "help" {
			args = []string{"help"}
		}
		output, err := h.command(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("help %s: %v\n%s", page, err, output)
		}
		listed["help "+page] = string(output)
	}
	for name, text := range listed {
		lower := strings.ToLower(text)
		for _, offer := range copilotOffers {
			if strings.Contains(lower, offer) {
				t.Errorf("%s offers the Copilot runtime (%q)", name, offer)
			}
		}
	}
	if used := copilotCalls(t, calls); used != "" {
		t.Fatalf("a normal build ran copilot:\n%s", used)
	}

	// doctor still reports the CLI for the quota, but never starts ACP and
	// counts no Copilot runtime.
	output, _ := h.command("doctor").CombinedOutput()
	if strings.Contains(copilotCalls(t, calls), "--acp") || strings.Contains(string(output), "Copilot CLI:") && !strings.Contains(string(output), "GitHub Copilot CLI:") {
		t.Errorf("doctor treats Copilot as a runtime:\n%s\ncalls: %s", output, copilotCalls(t, calls))
	}
}

var copilotBuild struct {
	once   sync.Once
	binary string
	err    error
}

// copilotSuiteBinary is the CLI built with the Copilot runtime's switch
// open, which only this test build sets.
func copilotSuiteBinary(t *testing.T) string {
	t.Helper()
	copilotBuild.once.Do(func() {
		copilotBuild.binary = filepath.Join(filepath.Dir(suiteBinary), "better-orchestrator-copilot")
		build := exec.Command("go", "build", "-o", copilotBuild.binary,
			"-ldflags", "-X github.com/jphwwu/better-orchestrator/internal/copilot.testGate=open", "./cmd/better-orchestrator")
		build.Dir = ".."
		if output, err := build.CombinedOutput(); err != nil {
			copilotBuild.err = err
			t.Logf("build the Copilot CLI:\n%s", output)
		}
	})
	if copilotBuild.err != nil {
		t.Fatal(copilotBuild.err)
	}
	return copilotBuild.binary
}

// With the switch open, a read-only Copilot worker and a writer run against
// the fake Copilot CLI through the CLI and MCP.
func TestCopilotWorkerRunsWithTheSwitchOpen(t *testing.T) {
	binary := copilotSuiteBinary(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "fake.log")
	copilottest.Install(t, executable)
	copilottest.Set(t, copilottest.LogVariable, log)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	h := newHarnessOf(t, http.NotFoundHandler(), binary)
	session := connectSession(h, "Copilot worker")

	readPath, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
		"repository": h.repo, "runtime": "copilot", "model": "auto", "task": "Read the code.", "read_paths": []string{readPath},
	})
	status := mcpJSON[core.RequestStatus](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID})
	if status.Status != "completed" || !strings.Contains(status.Reply, "Answer: Read the code.") || status.EffectiveModel != copilottest.ReportedAutoModel {
		t.Fatalf("Copilot request = %s %q, model %q (%s)", status.Status, status.Reply, status.EffectiveModel, status.Error)
	}

	if goruntime.GOOS == "darwin" {
		gitInCheckout(h, h.repo, "config", "user.name", "Fixture")
		gitInCheckout(h, h.repo, "config", "user.email", "fixture@example.invalid")
		gitInCheckout(h, h.repo, "commit", "--allow-empty", "-qm", "Start")
		writer := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{
			"repository": h.repo, "runtime": "copilot", "role": "writing", "model": "auto",
			"task": copilottest.Steps(copilottest.Step{Run: "echo new > new.txt"}, copilottest.Step{Git: "git add new.txt"}, copilottest.Step{Git: "git commit -m 'feat: add a file'"}),
		})
		status := mcpJSON[core.RequestStatus](h, session, "wait_for_reply", map[string]any{"request_id": writer.RequestID})
		changes := mcpJSON[map[string]any](h, session, "request_changes", map[string]any{"request_id": writer.RequestID})
		if shown, _ := json.Marshal(changes); status.Status != "completed" || !strings.Contains(string(shown), "new.txt") {
			t.Errorf("Copilot writer = %s %q (%s), changes %s", status.Status, status.Reply, status.Error, shown)
		}
		mcpJSON[map[string]any](h, session, "close_worker", map[string]any{"worker_id": writer.WorkerID})
		t.Cleanup(func() {
			parents, _ := filepath.Glob(filepath.Join(h.stateDir, "worktrees", "*"))
			for _, parent := range parents {
				_ = os.Chmod(parent, 0o700)
			}
		})
	}

	mcpJSON[map[string]any](h, session, "close_worker", map[string]any{"worker_id": receipt.WorkerID})
	pollUntil(t, func() bool {
		_, err := os.Stat(filepath.Join(h.stateDir, "copilot-home", receipt.WorkerID))
		return os.IsNotExist(err)
	})
	data, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(data), `"--acp","--no-auto-update","--disable-builtin-mcps","--sandbox"`) {
		t.Fatalf("the fake saw no Copilot start with the pinned arguments: %v\n%s", err, data)
	}
	var start struct{ Settings string }
	var settings struct {
		Sandbox struct {
			UserPolicy struct {
				Filesystem struct{ ReadwritePaths, ReadonlyPaths []string }
			}
		}
	}
	first, _, _ := strings.Cut(string(data), "\n")
	if err := errors.Join(json.Unmarshal([]byte(first), &start), json.Unmarshal([]byte(start.Settings), &settings)); err != nil {
		t.Fatalf("the settings of the first start: %v\n%s", err, first)
	}
	files := settings.Sandbox.UserPolicy.Filesystem
	if !slices.Contains(files.ReadonlyPaths, readPath) || slices.Contains(files.ReadwritePaths, readPath) {
		t.Errorf("the sandbox policy does not open the read path %s for reading alone: %+v", readPath, files)
	}
}

// The quota display accepts a token, but a worker never gets one: a setup
// without a stored login is refused before a worker exists.
func TestCopilotWorkerWithATokenButNoStoredLoginIsRefusedAtStart(t *testing.T) {
	binary := copilotSuiteBinary(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "fake.log")
	copilottest.Install(t, executable)
	copilottest.Set(t, copilottest.LogVariable, log)
	copilottest.Set(t, copilottest.ScenarioVariable, copilottest.SignedInByToken)
	t.Setenv("COPILOT_GITHUB_TOKEN", "dummy-value")
	t.Setenv("BETTER_ORCHESTRATOR_NO_SIGNIN_CHECK", "")
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	h := newHarnessOf(t, http.NotFoundHandler(), binary)

	message := mcpRefusal(h, connectSession(h, "Copilot worker"), "start_worker", map[string]any{"repository": h.repo, "runtime": "copilot", "task": "Read the code."})
	if !strings.Contains(message, "copilot login") || !strings.Contains(message, "COPILOT_GITHUB_TOKEN") || strings.Contains(message, "dummy-value") {
		t.Errorf("start with a token only = %q", message)
	}
	data, err := os.ReadFile(log)
	if err != nil || strings.Contains(string(data), `"--acp"`) {
		t.Errorf("a worker's Copilot started: %v\n%s", err, data)
	}
}
