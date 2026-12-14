package integration

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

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

// A read-only Copilot worker and a writer run against
// the fake Copilot CLI through the CLI and MCP.
func TestCopilotWorkersRunThroughCLIAndMCP(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "fake.log")
	copilottest.Install(t, executable)
	copilottest.Set(t, copilottest.LogVariable, log)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_CODEX", executable)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	h := newHarness(t, http.NotFoundHandler())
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
	h := newHarness(t, http.NotFoundHandler())

	message := mcpRefusal(h, connectSession(h, "Copilot worker"), "start_worker", map[string]any{"repository": h.repo, "runtime": "copilot", "task": "Read the code."})
	if !strings.Contains(message, "copilot login") || !strings.Contains(message, "COPILOT_GITHUB_TOKEN") || strings.Contains(message, "dummy-value") {
		t.Errorf("start with a token only = %q", message)
	}
	data, err := os.ReadFile(log)
	if err != nil || strings.Contains(string(data), `"--acp"`) {
		t.Errorf("a worker's Copilot started: %v\n%s", err, data)
	}
}
