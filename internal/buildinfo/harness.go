package buildinfo

import "strings"

// Harness IDs name the clients a coordinating agent can run in.
const (
	HarnessClaudeCode = "claude-code"
	HarnessCodex      = "codex"
	HarnessCopilot    = "copilot"
)

// restartStep is the step of every client whose reconnect is not measured.
const restartStep = "restart the session"

// Harness describes how a client reloads the MCP tools after an update.
type Harness struct {
	ID   string
	Name string
	// ClientNames are the ClientInfo.Name values measured from the client's
	// initialize request. A client whose name is not measured has none.
	ClientNames []string
	// Reconnect is the measured step that loads the new tools.
	Reconnect string
}

// Harnesses lists the supported clients. Measured on December 11, 2026:
// Claude Code 2.1.341 sends "claude-code" and Codex 0.176.0-alpha.10 sends
// "codex-mcp-client". Codex has no reconnect command (its /mcp only lists
// tools). Copilot CLI 1.0.124 was not run against a capture server, so its
// name is unknown. Both fall back to a restart.
var Harnesses = []Harness{
	{ID: HarnessClaudeCode, Name: "Claude Code", ClientNames: []string{"claude-code"}, Reconnect: "/mcp → Reconnect"},
	{ID: HarnessCodex, Name: "Codex", ClientNames: []string{"codex-mcp-client"}, Reconnect: restartStep},
	{ID: HarnessCopilot, Name: "Copilot CLI", Reconnect: restartStep},
}

// ReconnectHint tells a client how to load the new MCP tools. An unknown
// client gets the restart.
func ReconnectHint(clientName string) string {
	if harness, ok := harnessOf(clientName); ok && harness.ID == HarnessClaudeCode {
		return "reconnect this session (" + harness.Reconnect + ") to load the new tools"
	}

	return restartStep + " to load the new tools"
}

func harnessOf(clientName string) (Harness, bool) {
	for _, harness := range Harnesses {
		for _, name := range harness.ClientNames {
			if name == clientName {
				return harness, true
			}
		}
	}

	return Harness{}, false
}

// HarnessHints names the reconnect step of each listed harness, in the order
// of Harnesses, then the fallback for every other client.
func HarnessHints(ids []string) string {
	var parts []string
	for _, harness := range Harnesses {
		for _, id := range ids {
			if id != harness.ID {
				continue
			}
			step := harness.Reconnect
			if harness.ID == HarnessClaudeCode {
				step = "reconnect this session (" + step + ")"
			}
			parts = append(parts, "In "+harness.Name+", "+step+".")
			break
		}
	}
	if len(parts) == 0 {
		return "In any client, " + restartStep + "."
	}

	return strings.Join(parts, " ") + " In any other client, " + restartStep + "."
}
