package integration

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A shared MCP process that runs from another binary than the service's must
// not start the service while it is down, or the service would stay on that
// build after an update.
func TestSharedMCPFromAnotherBinaryDoesNotStartTheService(t *testing.T) {
	h := newSessionFixture(t)
	data, err := os.ReadFile(h.binary)
	if err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(t.TempDir(), "foreign-build")
	if err := os.WriteFile(foreign, append(data, 0), 0o700); err != nil {
		t.Fatal(err)
	}
	command := h.command("mcp", "--shared")
	command.Path = foreign
	command.Env = withAutostart(h)
	client := mcp.NewClient(&mcp.Implementation{Name: "orchestrator-test", Version: "0.1.0"}, nil)
	session, err := client.Connect(h.context, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	stopStartedService(h)
	stopService(h, syscall.SIGKILL)

	response, err := session.CallTool(h.context, &mcp.CallToolParams{Name: "list_workers", Arguments: map[string]any{}})
	if err != nil || !response.IsError {
		t.Fatalf("list_workers = %v, %v, want an error", response, err)
	}
	message := mcpText(response)
	if !strings.Contains(message, "foreign-build") || !strings.Contains(message, filepath.Base(h.binary)) || !strings.Contains(message, "scripts/update-service.sh") {
		t.Fatalf("error = %q, want both binaries and the update script named", message)
	}
	if pid, _ := servicePID(h); processAlive(pid) {
		t.Fatalf("a service runs (pid %d) although the foreign binary must not start one", pid)
	}
}
