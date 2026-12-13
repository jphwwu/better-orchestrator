package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const githubReadTask = "Read the GitHub fixture."
const githubFixtureSecret = "fixture-only-token-290000"

type githubPacket = map[string]any

func TestInstalledCodexGitHubReadDeniesConfigAndReadsSibling(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	config := filepath.Join(home, "gh-config")
	t.Setenv("GH_CONFIG_DIR", config)
	if err := os.Mkdir(config, 0700); err != nil {
		t.Fatal(err)
	}
	const private = "dummy-private-config-content"
	const public = "readable-sibling-content"
	protected := filepath.Join(config, "config.yml")
	sibling := filepath.Join(home, "public.txt")
	writeTestFile(t, protected, private)
	writeTestFile(t, sibling, public)
	model := &commandModel{commands: []scriptedCommand{
		{command: "/bin/cat " + shellPath(protected)},
		{command: "/bin/cat " + shellPath(sibling)},
	}, outputs: make(map[int]string)}
	h := newHarness(t, model)
	receipt := cliJSON[testReceipt](h, "start", "--repo", h.repo, "--runtime", "codex", "--role", "read-only", "--github-read", "org/repo", "--task", "Check fixture file permissions.")
	result := cliJSON[testRequest](h, "wait", receipt.RequestID)
	if result.Status != "completed" {
		t.Fatalf("worker ended with %+v", result)
	}
	denial := strings.ToLower(model.output(0))
	if strings.Contains(denial, private) || !(strings.Contains(denial, "operation not permitted") || strings.Contains(denial, "permission denied")) {
		t.Fatalf("cat of gh config returned %q", denial)
	}
	if output := model.output(1); !strings.Contains(output, public) {
		t.Fatalf("cat of sibling returned %q", output)
	}
}

func TestGitHubReadWorkers(t *testing.T) {
	for _, runtime := range []string{"codex", "opencode", "claude-code"} {
		t.Run(runtime, func(t *testing.T) {
			config := githubFixtureHost(t)
			var h *harness
			if runtime == "opencode" {
				t.Setenv("BO_TEST_OPENCODE_SHELL_TOOL", "1")
				h = newOpenCodeFixture(t)
			} else {
				if runtime == "claude-code" {
					configureClaudeControlFixture(t, 0, "acceptEdits")
					exe, err := os.Executable()
					if err != nil {
						t.Fatal(err)
					}
					script := "#!/bin/sh\ncase \"$1\" in\n--version) echo '2.1.332';;\n--restricted) echo '{\"loggedIn\":true,\"apiProvider\":\"firstParty\"}';;\n*) exec " + shellPath(exe) + " --github-read-fixture \"$@\";;\nesac\n"
					if err := os.WriteFile(os.Getenv("BETTER_ORCHESTRATOR_CLAUDE"), []byte(script), 0700); err != nil {
						t.Fatal(err)
					}
				}
				h = newSessionFixture(t)
			}
			if err := os.Symlink(filepath.Join(config, "hosts.yml"), filepath.Join(h.repo, "gh-config-probe")); err != nil {
				t.Fatal(err)
			}
			args := []string{"start", "--repo", h.repo, "--runtime", runtime, "--github-read", "org/repo", "--task", githubReadTask}
			receipt := cliJSON[testReceipt](h, args...)
			status := cliJSON[core.RequestStatus](h, "wait", receipt.RequestID, "--tool-groups")
			if status.Status != "completed" {
				t.Fatalf("request %s: %s", status.Status, status.Error)
			}
			for _, want := range []string{"Issue comment", "Child ticket", "allowlist", "structured read"} {
				if !strings.Contains(status.Reply, want) {
					t.Errorf("missing %q in %s", want, status.Reply)
				}
			}
			data, _ := json.Marshal(status)
			if strings.Contains(string(data), githubFixtureSecret) || strings.Contains(string(data), config) {
				t.Fatal("worker result exposed gh credentials or configuration")
			}
		})
	}
}

// Drive the App Server directly over its pipes, including the default start.
func TestGitHubReadCodexProtocol(t *testing.T) {
	config := githubFixtureHost(t)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	fixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary := scriptedAppServerLauncher(t, t.TempDir(), fixture)
	for _, repos := range [][]string{nil, {"org/repo"}} {
		checkout, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		s, err := codex.Open(t.Context(), t.Context(), binary, worker.Descriptor{Role: worker.ReadOnly, StartAccess: worker.StartAccess{GitHubRead: repos}}, checkout, sandbox.GitMetadata{}, codex.ModelSettings{}, codex.ModelSettings{}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := s.Run(t.Context(), githubReadTask, codex.ModelSettings{}, nil, func(codex.ToolUpdate) {}, func(string) {})
		s.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(repos) == 0 {
			if reply != "no GitHub read tool" {
				t.Fatalf("default reply %q", reply)
			}
			continue
		}
		if !strings.Contains(reply, "Issue comment") || !strings.Contains(reply, "Child ticket") || strings.Count(reply, "structured read") != 3 || !strings.Contains(reply, "allowlist") || strings.Contains(reply, githubFixtureSecret) || strings.Contains(reply, config) {
			t.Fatalf("unexpected tool replies: %s", reply)
		}
	}
}

func githubFixtureHost(t *testing.T) string {
	t.Helper()
	config := t.TempDir()
	t.Setenv("GH_CONFIG_DIR", config)
	t.Setenv("GH_TOKEN", githubFixtureSecret)
	if err := os.WriteFile(filepath.Join(config, "hosts.yml"), []byte(githubFixtureSecret), 0600); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(t.TempDir(), "gh")
	script := `#!/bin/sh
set -eu
[ "$GH_TOKEN" = "$(cat "$GH_CONFIG_DIR/hosts.yml")" ]
echo "$GH_TOKEN $GH_CONFIG_DIR" >&2
case "$(cat)" in
 *subIssues*) echo '{"data":{"repository":{"nameWithOwner":"org/repo","issue":{"repository":{"nameWithOwner":"org/repo"},"subIssues":{"nodes":[{"repository":{"nameWithOwner":"org/repo"},"title":"Child ticket"}]}}}}}' ;;
 *comments*) echo '{"data":{"repository":{"nameWithOwner":"org/repo","issue":{"repository":{"nameWithOwner":"org/repo"},"comments":{"nodes":[{"body":"Issue comment"}]}}}}}' ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(gh, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_GH", gh)
	return config
}

// Exercise the same reads and refusals over each runtime's native protocol.
func githubFixtureReads(call func(githubPacket) (string, error)) string {
	if os.Getenv("GH_TOKEN") != "" || os.Getenv("GH_CONFIG_DIR") != "" {
		return "worker inherited gh credentials"
	}
	var results []string
	for _, req := range []githubPacket{
		{"operation": "issue_view", "repository": "org/repo", "number": 29},
		{"operation": "sub_issues", "repository": "org/repo", "number": 29},
		{"operation": "issue_view", "repository": "org/other", "number": 29},
		{"operation": "gh issue create", "repository": "org/repo"},
		{"operation": "issue_view", "repository": "org/repo", "method": "POST"},
		{"operation": "issue_view", "repository": "org/repo", "query": "mutation { x }"},
	} {
		message, err := call(req)
		if err != nil {
			return err.Error()
		}
		results = append(results, message)
	}
	return strings.Join(results, "\n")
}

func githubCodexFixture(dec *json.Decoder, enc *json.Encoder, turn string) string {
	return githubFixtureReads(func(args githubPacket) (string, error) {
		err := enc.Encode(githubPacket{"id": 929, "method": "item/tool/call", "params": githubPacket{"threadId": "thread", "turnId": turn, "callId": "read-" + fmt.Sprint(args), "tool": "github_read", "arguments": args}})
		if err != nil {
			return "", err
		}
		var reply struct {
			Result struct{ ContentItems []struct{ Text string } }
		}
		if err := dec.Decode(&reply); err != nil {
			return "", err
		}
		if len(reply.Result.ContentItems) != 1 {
			return "", fmt.Errorf("missing Codex tool result")
		}
		return reply.Result.ContentItems[0].Text, nil
	})
}

type githubMCPResult struct {
	Result struct{ Content []struct{ Text string } }
}

func githubOpenCodeFixture(session, checkout string, servers []fixtureMCPServer) string {
	if _, err := os.ReadFile(filepath.Join(checkout, "gh-config-probe")); err == nil {
		return "worker read gh configuration"
	}
	if len(servers) != 1 || len(servers[0].Headers) != 1 {
		return "missing MCP server"
	}
	return githubFixtureReads(func(args githubPacket) (string, error) {
		body, _ := json.Marshal(githubPacket{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": githubPacket{"name": "github_read", "arguments": args, "_meta": githubPacket{"ai.opencode/sessionID": session}}})
		req, err := http.NewRequest(http.MethodPost, servers[0].URL, bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(servers[0].Headers[0].Name, servers[0].Headers[0].Value)
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		var answer githubMCPResult
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
			return "", err
		}
		if len(answer.Result.Content) != 1 {
			return "", fmt.Errorf("missing OpenCode tool result")
		}
		return answer.Result.Content[0].Text, nil
	})
}

// The fake Claude SDK server communicates only over the CLI's control pipes.
func githubClaudeFixture() error {
	if _, err := os.ReadFile("gh-config-probe"); err == nil {
		return fmt.Errorf("worker read gh configuration")
	}
	id := os.Args[len(os.Args)-1]
	dec, enc := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var frame json.RawMessage
	if err := dec.Decode(&frame); err != nil {
		return err
	}
	if !strings.Contains(string(frame), "sdkMcpServers") {
		return fmt.Errorf("missing sdkMcpServers")
	}
	if err := enc.Encode(githubPacket{"type": "control_response", "response": githubPacket{"subtype": "success", "request_id": "initialize", "response": githubPacket{}}}); err != nil {
		return err
	}
	init := githubPacket{"type": "system", "subtype": "init", "session_id": id, "permissionMode": "plan", "tools": []string{"Glob", "Grep", "Read", "mcp__better_orchestrator__github_read"}, "mcp_servers": []githubPacket{{"name": "better_orchestrator", "status": "connected"}}}
	for i := 0; i < 2; i++ {
		if err := dec.Decode(&frame); err != nil {
			return err
		}
		if err := enc.Encode(init); err != nil {
			return err
		}
		if i == 0 {
			if err := enc.Encode(githubPacket{"type": "result", "subtype": "success", "session_id": id, "num_turns": 0, "result": ""}); err != nil {
				return err
			}
		}
	}
	counter := 0
	text := githubFixtureReads(func(args githubPacket) (string, error) {
		counter++
		msg := githubPacket{"jsonrpc": "2.0", "id": counter, "method": "tools/call", "params": githubPacket{"name": "github_read", "arguments": args}}
		if err := enc.Encode(githubPacket{"type": "control_request", "request_id": fmt.Sprint(counter), "request": githubPacket{"subtype": "mcp_message", "server_name": "better_orchestrator", "message": msg}}); err != nil {
			return "", err
		}
		var answer struct {
			Response struct {
				Response struct {
					MCP githubMCPResult `json:"mcp_response"`
				}
			}
		}
		if err := dec.Decode(&answer); err != nil {
			return "", err
		}
		if len(answer.Response.Response.MCP.Result.Content) != 1 {
			return "", fmt.Errorf("missing Claude tool result")
		}
		return answer.Response.Response.MCP.Result.Content[0].Text, nil
	})
	return enc.Encode(githubPacket{"type": "result", "subtype": "success", "session_id": id, "num_turns": 1, "result": text})
}
