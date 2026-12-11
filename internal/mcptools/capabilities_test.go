package mcptools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// callTool runs an MCP tool against a private session's service, which no
// runtime program backs: the version reader and the sign-in check are fakes.
func callTool[T any](t *testing.T, name string, arguments map[string]any) T {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(`{"model":"sonnet"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service, err := core.NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	service.SetVersionReader(func(_ context.Context, runtime core.Runtime) (string, error) {
		return map[core.Runtime]string{core.RuntimeOpenCode: "2.5.1"}[runtime], nil
	})
	service.SetSignInCheck(func(context.Context, string, string) error { return nil })

	server, client := mcp.NewInMemoryTransports()
	host, err := newServer(InProcess{Service: service}, nil, nil).Connect(ctx, server, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	caller, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer caller.Close()

	result, err := caller.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil || result.IsError {
		t.Fatalf("%s = %+v, %v", name, result, err)
	}
	data, _ := json.Marshal(result.StructuredContent)
	var got T
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRuntimeCapabilitiesToolDescribesTheRuntimeForTheRole(t *testing.T) {
	report := callTool[core.RuntimeCapabilityReport](t, "runtime_capabilities", map[string]any{"runtime": "opencode", "role": "read-only"})

	if len(report.Runtimes) != 1 || report.Runtimes[0].Runtime != core.RuntimeOpenCode || report.Runtimes[0].Version != "2.5.1" ||
		len(report.Runtimes[0].Roles) != 1 || report.Runtimes[0].Roles[0].Role != "read-only" ||
		report.Runtimes[0].Roles[0].SendNow.Support != "supported" {
		t.Errorf("report = %+v", report)
	}
}

func TestRuntimeCapabilitiesToolWithoutArgumentsDescribesEveryRuntimeAndRole(t *testing.T) {
	report := callTool[core.RuntimeCapabilityReport](t, "runtime_capabilities", map[string]any{})

	if len(report.Runtimes) != 3 {
		t.Fatalf("report = %+v", report)
	}
	for _, entry := range report.Runtimes {
		if len(entry.Roles) != 2 {
			t.Errorf("%s has %d roles", entry.Runtime, len(entry.Roles))
		}
	}
}

func TestListModelsToolSaysClaudeCodeHasNoCatalog(t *testing.T) {
	report := callTool[core.ModelCatalogReport](t, "list_models", map[string]any{"runtime": "claude-code"})

	if len(report.Runtimes) != 1 || report.Runtimes[0].Catalog || report.Runtimes[0].DefaultModel != "sonnet" || report.Runtimes[0].Note == "" {
		t.Errorf("report = %+v", report)
	}
}
