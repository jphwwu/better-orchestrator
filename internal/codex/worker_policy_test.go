package codex

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const workerPolicyFixture = "scripted-worker-policy"

func TestCodexReadOnlyThreadUsesDeveloperToolsWithoutACache(t *testing.T) {
	selected, err := exec.Command("/usr/bin/xcode-select", "-p").Output()
	if err != nil {
		t.Skipf("active Apple developer tools are unavailable: %v", err)
	}

	developer := strings.TrimSpace(string(selected))
	git := filepath.Join(developer, "usr", "bin", "git")
	if _, err := os.Stat(git); err != nil {
		t.Skipf("active developer tools have no Git binary: %v", err)
	}

	t.Setenv("DEVELOPER_DIR", developer)
	t.Setenv("PATH", "/usr/bin:/bin")
	session, err := openPolicyFixture(t, worker.Descriptor{Role: worker.ReadOnly}, "never\n"+git)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
}

func TestCodexWriterReportsSandboxFailureWithoutApprovalByDefault(t *testing.T) {
	session, err := openPolicyFixture(t, worker.Descriptor{Role: worker.Writing}, "never")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	session.Approvals = &ApprovalObserver{Writable: true, ApprovalObserver: runtime.ApprovalObserver{
		Pending: func(string, runtime.Operation, func(runtime.Decision) error) { t.Error("unexpected pending approval") },
	}}
	var command ToolUpdate
	reply, err := session.Run(t.Context(), "Run the tests.", ModelSettings{}, nil, func(update ToolUpdate) {
		if update.ItemID == "test-command" {
			command = update
		}
	}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if command.Status != "failed" || command.ExitCode == nil || *command.ExitCode != 1 ||
		command.Output == nil || !strings.Contains(*command.Output, "Operation not permitted") {
		t.Errorf("sandbox failure missing from command result: %+v", command)
	}
	if reply != "go test ./... failed in the sandbox." {
		t.Errorf("reply = %q", reply)
	}
}

func TestCodexWorkerChecksEffectiveApprovalPolicy(t *testing.T) {
	for _, sample := range []struct {
		name       string
		role       worker.Role
		optIn      bool
		wirePolicy string
	}{
		{name: "writing opt-in", role: worker.Writing, optIn: true, wirePolicy: "on-request"},
		{name: "read-only opt-in is ignored", role: worker.ReadOnly, optIn: true, wirePolicy: "never"},
		{name: "server overrides the default", role: worker.Writing, wirePolicy: "never on-request"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			session, err := openPolicyFixture(t, worker.Descriptor{Role: sample.role, StartPolicy: worker.StartPolicy{AskApprovals: sample.optIn}}, sample.wirePolicy)
			if session != nil {
				defer session.Close()
			}
			if strings.Contains(sample.wirePolicy, " ") {
				if err == nil || !strings.Contains(err.Error(), "did not apply the requested") {
					t.Fatalf("server policy override should fail startup, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func openPolicyFixture(t *testing.T, descriptor worker.Descriptor, wirePolicy string) (*Session, error) {
	t.Helper()
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, workerPolicyFixture), []byte(wirePolicy), 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	return Open(t.Context(), t.Context(), binary, descriptor, checkout, sandbox.GitMetadata{}, ModelSettings{}, ModelSettings{}, "", nil)
}

func scriptWorkerPolicy() error {
	policies, err := os.ReadFile(workerPolicyFixture)
	if err != nil {
		return err
	}
	policy, developerGit, _ := strings.Cut(string(policies), "\n")
	expected, effective, overridden := strings.Cut(policy, " ")
	if !overridden {
		effective = expected
	}

	decoder, encoder := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var request struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Cwd, Sandbox, ApprovalPolicy, DeveloperInstructions string
				DynamicTools                                        []struct{ Name string }
				Config                                              struct {
					AllowLoginShell *bool `json:"allow_login_shell"`
					ShellPolicy     struct {
						Set map[string]string
					} `json:"shell_environment_policy"`
				}
			}
		}
		if err := decoder.Decode(&request); err != nil {
			return err
		}

		result := map[string]any{}
		switch request.Method {
		case "initialize":
		case "initialized":
			continue
		case "config/read":
			result["config"] = map[string]any{}
		case "thread/start":
			if request.Params.ApprovalPolicy != expected {
				return fmt.Errorf("approval policy = %q, want %q", request.Params.ApprovalPolicy, expected)
			}
			if developerGit != "" {
				config := request.Params.Config
				path := config.ShellPolicy.Set["PATH"]
				first, _, _ := strings.Cut(path, string(filepath.ListSeparator))
				if got := filepath.Join(first, "git"); got != developerGit {
					return fmt.Errorf("worker PATH = %q, want %s first", path, filepath.Dir(developerGit))
				}
				if config.AllowLoginShell == nil || *config.AllowLoginShell {
					return fmt.Errorf("login shells can replace the worker PATH")
				}
				if request.Params.Sandbox != "read-only" {
					return fmt.Errorf("worker sandbox = %q, want read-only", request.Params.Sandbox)
				}
			}
			sandboxType := "readOnly"
			if request.Params.Sandbox == "workspace-write" {
				sandboxType = "workspaceWrite"
				if expected == "never" {
					if !strings.Contains(request.Params.DeveloperInstructions, "report it in your reply") {
						return fmt.Errorf("worker instructions do not ask for a report of sandbox failures")
					}
					if len(request.Params.DynamicTools) != 1 || request.Params.DynamicTools[0].Name != "worktree_git" {
						return fmt.Errorf("worker cannot stage and commit without an approval callback")
					}
				}
			}

			// Codex trusts a folder that a writing thread names.
			if request.Params.Cwd != "" {
				return fmt.Errorf("thread/start names the folder %q", request.Params.Cwd)
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}

			result = map[string]any{
				"thread": map[string]string{"id": "thread"}, "cwd": cwd,
				"approvalPolicy": effective, "approvalsReviewer": "user",
				"sandbox": map[string]any{"type": sandboxType, "excludeTmpdirEnvVar": true, "excludeSlashTmp": true},
			}
		case "turn/start":
			if err := encoder.Encode(map[string]any{"id": request.ID, "result": map[string]any{"turn": map[string]string{"id": "turn"}}}); err != nil {
				return err
			}
			return scriptSandboxFailure(encoder)
		default:
			return fmt.Errorf("unexpected App Server method %q", request.Method)
		}
		if err := encoder.Encode(map[string]any{"id": request.ID, "result": result}); err != nil {
			return err
		}
	}
}

func scriptSandboxFailure(encoder *json.Encoder) error {
	emit := func(method string, params map[string]any) error {
		params["threadId"], params["turnId"] = "thread", "turn"
		return encoder.Encode(map[string]any{"method": method, "params": params})
	}
	if err := emit("turn/started", map[string]any{"turn": map[string]string{"id": "turn"}}); err != nil {
		return err
	}
	if err := emit("item/completed", map[string]any{"item": map[string]any{
		"id": "test-command", "type": "commandExecution", "command": "go test ./...", "status": "failed", "exitCode": 1,
		"aggregatedOutput": "sandbox-exec: sandbox_apply: Operation not permitted",
	}}); err != nil {
		return err
	}
	if err := emit("item/completed", map[string]any{"item": map[string]string{
		"type": "agentMessage", "text": "go test ./... failed in the sandbox.",
	}}); err != nil {
		return err
	}
	return emit("turn/completed", map[string]any{"turn": map[string]string{"id": "turn", "status": "completed"}})
}

func TestReadOnlyPythonHint(t *testing.T) {
	for _, policy := range []WorkerPolicy{ReadOnly, WorkspaceWrite} {
		options := policy.threadOptions("/w", "Review the diff.", "/p", "/e", "never", ModelSettings{}, false)
		instructions := options["developerInstructions"].(string)
		want := 0
		if policy == ReadOnly {
			want = 1
		}
		if strings.Count(instructions, "python3 -c 'print(42)'") != want {
			t.Fatal(instructions)
		}
	}
}
