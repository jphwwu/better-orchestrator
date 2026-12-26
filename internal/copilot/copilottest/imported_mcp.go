package copilottest

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ImportedMCPToolTask asks the fake to call a tool of a named imported server.
const ImportedMCPToolTask = "Call imported MCP tool: "

const DiagnosticErrorTask = "Report a synthetic provider failure."

// Echo only the test's known values, and only if the worker actually
// received them. No server runs and the prompt contains no credentials.
func (s *server) diagnosticError(id json.RawMessage) error {
	servers, err := importedMCPServers()
	if err != nil {
		return err
	}
	var local struct {
		Env  map[string]string
		Args []string
	}
	var remote struct{ Headers map[string]string }
	if json.Unmarshal(servers["local"], &local) != nil || json.Unmarshal(servers["remote"], &remote) != nil ||
		local.Env["API_TOKEN"] != "fragNorthfragSouth" || local.Env["DB_PASSWORD"] != "v8K" ||
		!slices.Equal(local.Args, []string{"--token=argumentFixture"}) || remote.Headers["Authorization"] != "Bearer mcpHeaderFixture" {
		return errors.New("missing synthetic MCP configuration")
	}
	token := local.Env["API_TOKEN"]
	echo := local.Env["DB_PASSWORD"] + " " + strings.TrimPrefix(local.Args[0], "--token=") + " " +
		strings.TrimPrefix(remote.Headers["Authorization"], "Bearer ")
	if err := s.say("reply-control "+token[:len("fragNorth")], token[len("fragNorth"):]+" "+echo); err != nil {
		return err
	}
	message := "provider-control " + echo + " " + token + " rejected sk-fixture999999999"
	s.writeHome(message)
	if err := s.event("session.error", packet{"errorType": "query", "message": message}); err != nil {
		return err
	}
	return s.finish(id, "end_turn")
}

// Copilot 1.0.125 honors cwd for imported stdio servers. Without it they
// start in the session directory. They run outside the sandbox and inherit
// Copilot's process environment. The fake reports the measured connection
// sequence without launching an imported command.
func (s *server) connectImportedMCPServers() (func() error, error) {
	servers, err := importedMCPServers()
	if err != nil {
		return nil, err
	}
	names := slices.Sorted(maps.Keys(servers))
	for _, name := range names {
		if err := s.reportImportedMCPStatus(name, "pending"); err != nil {
			return nil, err
		}
	}
	return func() error {
		state := "connected"
		switch {
		case scenario(ImportedMCPNeedsAuth):
			state = "needs-auth"
		case scenario(ImportedMCPFails):
			state = "failed"
		}
		for _, name := range names {
			if err := s.reportImportedMCPStatus(name, state); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

func (s *server) reportImportedMCPStatus(name, status string) error {
	event := packet{"serverName": name, "status": status, "configSource": "user"}
	if status == "failed" || status == "needs-auth" {
		event["error"] = "fixture-runtime-secret"
	}
	return s.event("session.mcp_server_status_changed", event)
}

func importedMCPServers() (map[string]json.RawMessage, error) {
	if os.Getenv("COPILOT_HOME") == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(os.Getenv("COPILOT_HOME"), "mcp-config.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var config struct{ MCPServers map[string]json.RawMessage }
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	return config.MCPServers, nil
}

// Measured with 1.0.125: a server allowance skips every permission request
// for its tools, and server(tool) skips the one named tool's requests. An
// unallowed call asks once with kind "other", the bare tool name and its
// arguments in rawInput. The request does not identify the server.
func (s *server) importedMCPTool(promptID json.RawMessage, name string) error {
	servers, err := importedMCPServers()
	if err != nil {
		return err
	}
	if _, found := servers[name]; !found {
		return errors.New("the fake tool's MCP server was not imported")
	}
	const tool = "fixture"
	call := packet{
		"toolCallId": "imported-mcp-tool", "kind": "other", "title": tool,
		"status": "pending", "rawInput": packet{"query": "fixture"},
	}
	allowed := slices.Contains(os.Args, "--allow-tool="+name) ||
		slices.Contains(os.Args, "--allow-tool="+name+"("+tool+")")
	if !allowed {
		allowed, err = s.requestPermission(call)
		if err != nil {
			return err
		}
	}
	reply := "Imported MCP tool refused"
	if allowed {
		reply = "Imported MCP tool ran"
		// The tool call's title is "<server>-<tool>", as measured with Copilot
		// CLI 1.0.129 for the service's own Git tool and a stdio imported
		// server; the permission request above keeps the bare tool name
		// (measured).
		if err := s.update(packet{"sessionUpdate": "tool_call", "toolCallId": "imported-mcp-tool", "title": name + "-" + tool, "kind": "other", "status": "pending"}); err != nil {
			return err
		}
		if err := s.update(packet{"sessionUpdate": "tool_call_update", "toolCallId": "imported-mcp-tool", "status": "completed"}); err != nil {
			return err
		}
	}
	if err := s.say(reply); err != nil {
		return err
	}
	return s.finish(promptID, "end_turn")
}
