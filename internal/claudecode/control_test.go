package claudecode

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

func TestClaudeCodeGrantCoversTheOnePartBesidesReadsOrSaysWhyNot(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scope := &sandbox.Scope{Checkout: checkout, LookPath: exec.LookPath}
	for input, want := range map[string]string{
		`{"command":"ls && go test ./... 2>&1 | tail -n 5"}`:    "go test *",
		`{"command":"go test ./...","run_in_background":true}`:  "no grant: the command runs in the background",
		`{"command":"ls && sh -c 'go test ./...'"}`:             "no grant: sh can reach",
		`{"command":"go vet ./... && go test ./..."}`:           "no grant: more than one part",
		`{"command":"ls && FOO=1 go test ./..."}`:               "no grant: a variable assignment",
		`{"command":"cd .. && go test ./..."}`:                  `no grant: "cd .." changes the directory`,
		`{"command":"find . -name x -exec go test ';' && ls"}`:  "no grant: find can reach",
		`{"command":"go test ./... | xargs echo"}`:              "no grant: more than one part",
		`{"command":"ls && python3 -c 'print(1)'"}`:             "no grant: python3 runs code given on the command line",
		`{"command":"ls && bash -c 'go test ./...' | head -1"}`: "no grant: bash can reach",
	} {
		invocation, err := controlRequest{ToolName: "Bash", Input: json.RawMessage(input)}.grantable(checkout, scope)
		got := ""
		if err != nil {
			got = "no grant: " + err.Error()
		} else {
			got = invocation.Pattern().String()
		}
		if !strings.HasPrefix(got, want) {
			t.Errorf("grantable(%s) = %q, want %q", input, got, want)
		}
	}
}

func TestClaudeCodeAnswersPermissionsWithoutAskingByDefault(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	launch := launcher{checkout: checkout, scope: &sandbox.Scope{Checkout: checkout, LookPath: exec.LookPath}}
	for _, sample := range []struct {
		name, tool, input, behavior string
	}{
		{"read", "Bash", `{"command":"pwd"}`, "allow"},
		{"network", "Bash", `{"command":"curl https://example.com"}`, "deny"},
		{"simulator", "Bash", `{"command":"xcrun simctl list"}`, "deny"},
		{"background", "Bash", `{"command":"sleep 1","run_in_background":true}`, "deny"},
		{"protected edit", "Write", `{"file_path":".claude/settings.json","content":"{}"}`, "deny"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			stream, reply, err := newControlStream(t.Context(), &exec.Cmd{})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.close()
			defer reply.Close()

			request := controlRequest{ToolName: sample.tool, ToolUseID: "toolu_1", Input: json.RawMessage(sample.input)}
			if err := stream.requestPermission("1", request, launch, nil); err != nil {
				t.Fatal(err)
			}

			var response struct {
				Response struct{ Response controlDecision }
			}
			if err := json.NewDecoder(reply).Decode(&response); err != nil {
				t.Fatal(err)
			}
			decision := response.Response.Response
			if decision.Behavior != sample.behavior {
				t.Fatalf("decision = %+v, want %s", decision, sample.behavior)
			}
			if sample.behavior == "deny" && !strings.Contains(decision.Message, "approvals are disabled") {
				t.Errorf("denial did not explain why approvals are unavailable: %q", decision.Message)
			}
			wantRefusal := ""
			if sample.behavior == "deny" {
				wantRefusal = runtime.ApprovalsDisabled
			}
			if got := stream.takeRefusal("toolu_1"); got != wantRefusal {
				t.Errorf("refusal for the request history = %q, want %q", got, wantRefusal)
			}
		})
	}
}

func TestClaudeCodeDeniesUnsupportedGitWritesWithoutApproval(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	launch := launcher{checkout: checkout, scope: &sandbox.Scope{Checkout: checkout, Commits: true, LookPath: exec.LookPath}}

	for _, test := range []struct {
		command    string
		background bool
	}{
		{"git commit -m change -- file", false},
		{"git commit -C HEAD", false},
		{"git commit --reuse-message=HEAD", false},
		{"git add file && go test ./...", false},
		{"git switch other && git commit -m change", false},
		{"git -C ../other add file", false},
		{"git add file", true},
	} {
		t.Run(test.command, func(t *testing.T) {
			observer := &runtime.ApprovalObserver{Pending: func(_ string, op runtime.Operation, _ func(runtime.Decision) error) {
				t.Fatalf("unsupported Git write was offered for approval: %+v", op)
			}}

			stream, reply, err := newControlStream(t.Context(), &exec.Cmd{})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.close()
			defer reply.Close()

			input, err := json.Marshal(map[string]any{"command": test.command, "run_in_background": test.background})
			if err != nil {
				t.Fatal(err)
			}
			request := controlRequest{ToolName: "Bash", ToolUseID: "toolu_git", Input: input}
			if err := stream.requestPermission("1", request, launch, observer); err != nil {
				t.Fatal(err)
			}

			var response struct {
				Response struct{ Response controlDecision }
			}
			if err := json.NewDecoder(reply).Decode(&response); err != nil {
				t.Fatal(err)
			}
			decision := response.Response.Response
			if decision.Behavior != "deny" || decision.Message != sandbox.DeclinedGit(test.command) || decision.UpdatedInput != nil {
				t.Errorf("expected a runtime denial and Git guidance, got %+v", decision)
			}
		})
	}
}

func claudePermissionDecision(t *testing.T, launch launcher, command string) controlDecision {
	t.Helper()
	stream, reply, err := newControlStream(t.Context(), &exec.Cmd{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.close()
	defer reply.Close()

	input, err := json.Marshal(map[string]any{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	observer := &runtime.ApprovalObserver{Pending: func(_ string, op runtime.Operation, _ func(runtime.Decision) error) {
		t.Errorf("%q was offered for approval: %+v", command, op)
	}}
	request := controlRequest{ToolName: "Bash", ToolUseID: "toolu_git", Input: input}
	if err := stream.requestPermission("1", request, launch, observer); err != nil {
		t.Fatal(err)
	}

	var response struct {
		Response struct{ Response controlDecision }
	}
	if err := json.NewDecoder(reply).Decode(&response); err != nil {
		t.Fatal(err)
	}
	return response.Response.Response
}

func TestClaudeCodeRefusesCommitsOfAWorkerWithCommitNever(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	launch := launcher{
		checkout: checkout, git: sandbox.GitMetadata{NoCommit: true},
		scope: &sandbox.Scope{Checkout: checkout, Commits: true, NoCommit: true, LookPath: exec.LookPath},
	}

	for _, command := range []string{
		"git commit -m change",
		"git add -A && git commit -m change",
		"git commit --amend --no-edit",
		`git commit -m "$(cat message)"`,
		"git -C . commit -m change",
	} {
		decision := claudePermissionDecision(t, launch, command)
		if decision.Behavior != "deny" || decision.Message != sandbox.CommitRefusal() || decision.UpdatedInput != nil {
			t.Errorf("%q: decision = %+v, want a denial naming git commit and commit: never", command, decision)
		}
	}
}

func TestClaudeCodeStillStagesForAWorkerWithCommitNever(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	launch := launcher{
		checkout: checkout, git: sandbox.GitMetadata{NoCommit: true},
		scope: &sandbox.Scope{Checkout: checkout, Commits: true, NoCommit: true, LookPath: exec.LookPath},
	}

	// The fixture has no verified worktree, so the broker fails; what matters
	// is that staging goes to the broker and is not refused as a commit.
	decision := claudePermissionDecision(t, launch, "git add a.txt")
	if strings.Contains(decision.Message, "commit: never") || strings.Contains(decision.Message, sandbox.CommitRefusal()) {
		t.Errorf("staging was refused as a commit: %+v", decision)
	}
}

func TestClaudeCodeRecordsOnlyTheFinalHostResultOnTheMatchingTool(t *testing.T) {
	success, failure := 0, 3
	deny, allow := runtime.Deny, runtime.AllowOnce
	for _, sample := range []struct {
		name       string
		exitCode   int
		fallback   bool
		decision   *runtime.Decision
		withdrawn  bool
		wantExit   *int
		wantStatus string
	}{
		{name: "host success", wantExit: &success, wantStatus: "completed"},
		{name: "host failure", exitCode: 3, wantExit: &failure, wantStatus: "failed"},
		{name: "fallback disabled", exitCode: 3, fallback: true, wantExit: &failure, wantStatus: "failed"},
		{name: "fallback denied", exitCode: 3, fallback: true, decision: &deny, wantExit: &failure, wantStatus: "failed"},
		{name: "fallback allowed", exitCode: 3, fallback: true, decision: &allow, wantStatus: "completed"},
		{name: "withdrawn", exitCode: 3, withdrawn: true, wantStatus: "completed"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			stream, reply, err := newControlStream(t.Context(), &exec.Cmd{})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.close()
			defer reply.Close()

			const callbackID, toolID = "permission_1", "toolu_go_test"
			result := &hostToolResult{itemID: toolID, exitCode: sample.exitCode}
			hostAnswer := controlDecision{Behavior: "allow", UpdatedInput: json.RawMessage(`{"command":"show host report"}`)}
			if sample.fallback {
				var observer *runtime.ApprovalObserver
				if sample.decision != nil {
					observer = &runtime.ApprovalObserver{Pending: func(_ string, _ runtime.Operation, answer func(runtime.Decision) error) {
						if err := answer(*sample.decision); err != nil {
							t.Fatal(err)
						}
					}}
				}
				pending := pendingAnswer{allowed: controlDecision{Behavior: "allow"}, denied: hostAnswer, hostResult: result}
				if err := stream.ask(callbackID, runtime.Operation{ItemID: toolID}, pending, observer); err != nil {
					t.Fatal(err)
				}
			} else if err := stream.sendHostAnswer(callbackID, hostAnswer, result); err != nil {
				t.Fatal(err)
			}
			if sample.withdrawn {
				stream.withdraw(callbackID, nil)
			}

			var updates []runtime.ToolUpdate
			turn := turnUpdates{id: "session", hostExit: stream.takeHostExit, tool: func(update runtime.ToolUpdate) {
				updates = append(updates, update)
			}}
			turn.observeMessage(json.RawMessage(`{"content":[
				{"type":"tool_use","id":"toolu_go_test","name":"Bash","input":{"command":"go test ./..."}},
				{"type":"tool_result","tool_use_id":"toolu_other","content":"unrelated"},
				{"type":"tool_result","tool_use_id":"toolu_go_test","content":"test output"}
			]}`))

			if len(updates) != 3 || updates[1].ExitCode != nil {
				t.Fatalf("host result was applied to an unrelated tool: %+v", updates)
			}
			got := updates[2]
			if got.ItemID != toolID || got.Status != sample.wantStatus || (got.ExitCode == nil) != (sample.wantExit == nil) {
				t.Fatalf("test tool result = %+v, want status %q and exit code %v", got, sample.wantStatus, sample.wantExit)
			}
			if got.ExitCode != nil && *got.ExitCode != *sample.wantExit {
				t.Errorf("test exit code = %d, want %d", *got.ExitCode, *sample.wantExit)
			}
		})
	}
}
