package mcptools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSessionInfoReportsBuildsAndReconnectsOnlyWhenTheyDiffer(t *testing.T) {
	current := buildinfo.Current()
	other := buildinfo.Build{Version: "v1.2.3", Commit: "0123456789ab"}
	for _, test := range []struct {
		name    string
		service *buildinfo.Build
		hint    string
	}{
		{"same", &current, ""},
		{"different", &other, "reconnect this session (/mcp → Reconnect) to load the new tools"},
		{"older service without build metadata", nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			serverTransport, clientTransport := mcp.NewInMemoryTransports()
			server, err := newServer(InProcess{}, func(context.Context) SessionInfo {
				return SessionInfo{ServiceBuild: test.service}
			}, nil).Connect(t.Context(), serverTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			if got := client.InitializeResult().ServerInfo.Version; got != current.String() {
				t.Errorf("MCP server version = %q, want %q", got, current)
			}
			call, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "session_info"})
			if err != nil || call.IsError {
				t.Fatalf("session_info = %+v, %v", call, err)
			}
			data, err := json.Marshal(call.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				MCPBuild      buildinfo.Build  `json:"mcp_build"`
				ServiceBuild  *buildinfo.Build `json:"service_build"`
				ReconnectHint string           `json:"reconnect_hint"`
			}
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			if result.MCPBuild != current || result.ReconnectHint != test.hint {
				t.Errorf("session_info = %s, want MCP build %s and hint %q", data, current, test.hint)
			}
			if (result.ServiceBuild == nil) != (test.service == nil) || test.service != nil && *result.ServiceBuild != *test.service {
				t.Errorf("session_info = %s, want service build %v", data, test.service)
			}
		})
	}
}
