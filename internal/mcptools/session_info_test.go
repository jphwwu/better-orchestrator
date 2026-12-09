package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSessionInfoReportsBuildsAndReconnectsOnlyWhenTheyDiffer(t *testing.T) {
	current := buildinfo.Build{Version: "v1.2.3", Commit: "0123456789ab", Date: "2026-12-08T10:00:00Z"}
	newer := buildinfo.Build{Version: "v1.2.4", Commit: "abcdef012345", Date: "2026-12-09T10:00:00Z"}
	older := buildinfo.Build{Version: "v1.2.2", Commit: "abcdef678901", Date: "2026-12-07T10:00:00Z"}
	unknown := buildinfo.Build{Version: "(devel)"}
	for _, test := range []struct {
		name       string
		process    buildinfo.Build
		service    *buildinfo.Build
		serviceErr error
		hint       string
	}{
		{"same", current, &current, nil, ""},
		{"newer service", current, &newer, nil, "reconnect this session (/mcp → Reconnect) to load the new tools"},
		{"older service", current, &older, nil, "the MCP process is newer than the service; run better-orchestrator update"},
		{"unknown service commit", current, &unknown, nil, ""},
		{"unknown MCP commit", unknown, &newer, nil, ""},
		{"older service without build metadata", current, nil, local.ErrServiceBuildUnsupported, "the service predates build reporting; run better-orchestrator update"},
		{"unreachable service", current, nil, errors.New("unreachable"), ""},
		{"timed-out service", current, nil, context.DeadlineExceeded, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			serverTransport, clientTransport := mcp.NewInMemoryTransports()
			server, err := newServerWithBuild(InProcess{}, func(ctx context.Context) SessionInfo {
				return (SessionInfo{}).WithServiceBuild(ctx, func(context.Context) (local.ServiceIdentity, error) {
					if test.serviceErr != nil {
						return local.ServiceIdentity{}, test.serviceErr
					}
					return local.ServiceIdentity{Build: *test.service}, nil
				})
			}, nil, test.process).Connect(t.Context(), serverTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			if got := client.InitializeResult().ServerInfo.Version; got != test.process.String() {
				t.Errorf("MCP server version = %q, want %q", got, test.process)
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
			if result.MCPBuild != test.process || result.ReconnectHint != test.hint {
				t.Errorf("session_info = %s, want MCP build %s and hint %q", data, test.process, test.hint)
			}
			if (result.ServiceBuild == nil) != (test.service == nil) || test.service != nil && *result.ServiceBuild != *test.service {
				t.Errorf("session_info = %s, want service build %v", data, test.service)
			}
		})
	}
}
