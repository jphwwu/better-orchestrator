package tui

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestWorkerDetailsShowTheMCPServerSelection(t *testing.T) {
	m := headerTestModel(t, 150)
	detail := func() string { return ansi.Strip(strings.Join(m.workerDetailLines(80), "\n")) }
	if got := detail(); strings.Contains(got, "MCP server") {
		t.Errorf("omitted selection added an MCP row: %s", got)
	}
	m.data.Workers[0].MCPServers = []string{"alpha", "beta"}
	if got := detail(); !strings.Contains(got, "MCP server alpha") || !strings.Contains(got, "MCP server beta") {
		t.Errorf("details do not name the chosen servers: %s", got)
	}
	m.data.Workers[0].MCPServers = []string{}
	if got := detail(); !strings.Contains(got, "MCP servers: none") {
		t.Errorf("details do not show the explicit empty selection: %s", got)
	}
}

func TestWorkerDetailsShowCopilotMCPConnectionStates(t *testing.T) {
	m := headerTestModel(t, 150)
	if err := json.Unmarshal([]byte(`{"mcp_server_statuses":[
		{"name":"alpha","state":"connected"},
		{"name":"beta","state":"failed"},
		{"name":"login","state":"needs-auth","detail":"Skipped before launch"}
	]}`), &m.data.Workers[0]); err != nil {
		t.Fatal(err)
	}
	got := ansi.Strip(strings.Join(m.workerDetailLines(80), "\n"))
	for _, want := range []string{"alpha · connected", "beta · failed", "login · needs-auth", "Skipped before launch"} {
		if !strings.Contains(got, want) {
			t.Errorf("details do not include %q: %s", want, got)
		}
	}
}
