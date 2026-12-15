package opencode

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGitHubReadOnlyOpenCodeWorkerGetsNoShellTool(t *testing.T) {
	for _, repos := range [][]string{nil, {"org/repo"}} {
		server := newWorkerTool(false, repos)
		server.Token, server.Host = "worker", "example.com"
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Authorization", "Bearer worker")
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		reply := w.Body.String()
		if strings.Contains(reply, `"name":"github_read"`) != (len(repos) > 0) || strings.Contains(reply, `"name":"shell"`) {
			t.Fatalf("repos %v: %s", repos, reply)
		}
	}
}

func TestGitHubReadOpenCodeReturnsResultInActiveSession(t *testing.T) {
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte(`#!/bin/sh
echo '{"data":{"repository":{"nameWithOwner":"org/repo","issue":{"repository":{"nameWithOwner":"org/repo"},"title":"OpenCode issue"}}}}'
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTER_ORCHESTRATOR_GH", gh)
	server := newWorkerTool(false, []string{"org/repo"})
	server.Token, server.Host = "worker", "example.com"
	server.setSession("session")
	session := &Session{shellTool: server}
	turn := &turnUpdates{shellToolTurn: server.beginTurn()}
	defer turn.endHostRuns()
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"github_read","arguments":{"operation":"issue_view","repository":"org/repo","number":1},"_meta":{"ai.opencode/sessionID":"session"}}}`))
	req.Header.Set("Authorization", "Bearer worker")
	reply := make(chan string, 1)
	go func() { w := httptest.NewRecorder(); server.ServeHTTP(w, req); reply <- w.Body.String() }()
	select {
	case call := <-server.calls:
		session.runShellTool(t.Context(), turn, call)
	case result := <-reply:
		t.Fatalf("refused call: %s", result)
	case <-time.After(time.Second):
		t.Fatal("missing MCP call")
	}
	if got := <-reply; !strings.Contains(got, "OpenCode issue") {
		t.Fatalf("tool reply %s", got)
	}
}
