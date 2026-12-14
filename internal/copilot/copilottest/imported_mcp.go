package copilottest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
)

// ImportedMCPToolTask asks the fake to call a tool of a named imported server.
const ImportedMCPToolTask = "Call imported MCP tool: "

// The tool title, kind and permission request are fixture conventions. The
// real CLI's shape for an imported server still has to be measured.
func (s *server) importedMCPTool(promptID json.RawMessage, name string) error {
	data, err := os.ReadFile(filepath.Join(os.Getenv("COPILOT_HOME"), "mcp-config.json"))
	if err != nil {
		return err
	}
	var config struct{ MCPServers map[string]json.RawMessage }
	if err := json.Unmarshal(data, &config); err != nil {
		return err
	}
	if _, found := config.MCPServers[name]; !found {
		return errors.New("the fake tool's MCP server was not imported")
	}
	call := packet{"toolCallId": "imported-mcp-tool", "kind": "other", "title": name + "/fixture", "status": "pending"}
	allowed := slices.Contains(os.Args, "--allow-tool="+name)
	if !allowed {
		allowed, err = s.requestPermission(call)
		if err != nil {
			return err
		}
	}
	reply := "Imported MCP tool refused"
	if allowed {
		reply = "Imported MCP tool ran"
	}
	if err := s.say(reply); err != nil {
		return err
	}
	return s.finish(promptID, "end_turn")
}
