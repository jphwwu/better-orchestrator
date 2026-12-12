package claudecode

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestGitHubReadClaudeVerifiesOnlyItsOwnMCPServerAndTool(t *testing.T) {
	s := Session{role: worker.ReadOnly, id: "session", launch: launcher{githubRead: []string{"org/repo"}}}
	args := s.command(context.Background()).Args
	if !s.controlled() || !slices.Contains(args, "mcp__better_orchestrator__github_read") || slices.Contains(args, "mcp__*") {
		t.Fatalf("command %v", args)
	}
	event := streamEvent{SessionID: "session", PermissionMode: "plan", Tools: []string{"Read", "Grep", "Glob", "mcp__better_orchestrator__github_read"}, MCPServers: []json.RawMessage{json.RawMessage(`{"name":"better_orchestrator","status":"connected"}`)}}
	if err := s.verifyWritingInit(event); err != nil {
		t.Fatal(err)
	}
	event.MCPServers = append(event.MCPServers, json.RawMessage(`{"name":"other","status":"connected"}`))
	if err := s.verifyWritingInit(event); err == nil {
		t.Fatal("accepted another MCP server")
	}
}

func TestGitHubReadClaudeAllowsOnlyConfiguredMCPTool(t *testing.T) {
	for _, c := range []struct {
		name  string
		repos []string
		want  string
	}{{githubTool, nil, "deny"}, {"mcp__other__github_read", []string{"a/b"}, "deny"}, {githubTool, []string{"a/b"}, "allow"}} {
		stream, reply, err := newControlStream(t.Context(), &exec.Cmd{})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.close()
		defer reply.Close()
		request := controlRequest{ToolName: c.name, Input: json.RawMessage(`{}`)}
		if err := stream.requestPermission("1", request, launcher{role: worker.ReadOnly, githubRead: c.repos}, nil); err != nil {
			t.Fatal(err)
		}
		var msg struct {
			Response struct{ Response controlDecision }
		}
		if err := json.NewDecoder(reply).Decode(&msg); err != nil || msg.Response.Response.Behavior != c.want {
			t.Fatalf("tool %s: %v, %v", c.name, msg, err)
		}
	}
}

func TestGitHubReadClaudeReturnsResultOverControlPipe(t *testing.T) {
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte(`#!/bin/sh
echo '{"data":{"repository":{"nameWithOwner":"org/repo","issue":{"repository":{"nameWithOwner":"org/repo"},"title":"Claude issue"}}}}'
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_GH", gh)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	stream := &controlStream{context: t.Context(), input: writer, encoder: json.NewEncoder(writer)}
	session := Session{launch: launcher{githubRead: []string{"org/repo"}}}
	request := controlRequest{Subtype: "mcp_message", ServerName: "better_orchestrator", Message: json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"github_read","arguments":{"operation":"issue_view","repository":"org/repo","number":1}}}`)}
	if err := session.answerGitHubMCP(stream, "worker-call", request, true); err != nil {
		t.Fatal(err)
	}
	var response json.RawMessage
	if err := json.NewDecoder(reader).Decode(&response); err != nil || !strings.Contains(string(response), "Claude issue") {
		t.Fatalf("response %s, error %v", response, err)
	}
}
