package mcptools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSessionInfoNamesTheReconnectStepOfTheConnectedClient(t *testing.T) {
	current := buildinfo.Build{Version: "v1.2.3", Commit: "0123456789ab", Date: "2026-12-08T10:00:00Z"}
	newer := buildinfo.Build{Version: "v1.2.4", Commit: "abcdef012345", Date: "2026-12-09T10:00:00Z"}
	const restart = "restart the session to load the new tools"

	// The shared service is newer than this MCP process. A private session's
	// service is its own process, so only the binary on disk can be newer.
	paths := []struct {
		name string
		info SessionInfo
		// stale is whether the session should name a reconnect step.
		stale bool
	}{
		{"shared", SessionInfo{ServiceBuild: &newer}, true},
		{"private after an update", SessionInfo{ServiceBuild: &current, InstalledBuild: &newer}, true},
		{"private with an unchanged binary", SessionInfo{ServiceBuild: &current, InstalledBuild: &current}, false},
		{"private with an unreadable binary", SessionInfo{ServiceBuild: &current}, false},
	}
	for _, test := range []struct {
		client string
		want   string
	}{
		{"claude-code", "reconnect this session (/mcp → Reconnect) to load the new tools"},
		{"codex-mcp-client", restart},
		{"unheard-of-client", restart},
	} {
		for _, path := range paths {
			t.Run(test.client+"/"+path.name, func(t *testing.T) {
				serverTransport, clientTransport := mcp.NewInMemoryTransports()
				server, err := newServerWithBuild(InProcess{}, func(context.Context) SessionInfo { return path.info }, nil, current).
					Connect(t.Context(), serverTransport, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer server.Close()
				client, err := mcp.NewClient(&mcp.Implementation{Name: test.client, Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()

				call, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "session_info"})
				if err != nil || call.IsError {
					t.Fatalf("session_info = %+v, %v", call, err)
				}
				data, _ := json.Marshal(call.StructuredContent)
				var result struct {
					ReconnectHint string `json:"reconnect_hint"`
					Client        string `json:"client"`
				}
				if err := json.Unmarshal(data, &result); err != nil {
					t.Fatal(err)
				}
				want := ""
				if path.stale {
					want = test.want
				}
				if result.ReconnectHint != want || result.Client != test.client {
					t.Errorf("session_info = %s, want hint %q and client %q", data, want, test.client)
				}
			})
		}
	}
}
