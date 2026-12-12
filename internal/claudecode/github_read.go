package claudecode

import (
	"encoding/json"

	"github.com/jphwwu/better-orchestrator/internal/githubread"
)

const githubServer = "better_orchestrator"
const githubTool = "mcp__" + githubServer + "__" + githubread.ToolName

// SDK-hosted MCP uses the worker's existing control pipes. No address or
// credential is placed in Claude's command, settings, or environment.
func (s *Session) answerGitHubMCP(stream *controlStream, id string, request controlRequest, canRead bool) error {
	var message struct {
		ID     json.RawMessage
		Method string
		Params struct {
			Name            string
			Arguments       json.RawMessage
			ProtocolVersion string
		}
	}
	var result any
	var failure string
	if len(s.launch.githubRead) == 0 || request.ServerName != githubServer || json.Unmarshal(request.Message, &message) != nil {
		failure = "unavailable MCP server"
	} else {
		switch message.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": message.Params.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": githubServer, "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{githubread.Tool(s.launch.githubRead)}}
		case "ping", "notifications/initialized":
			result = map[string]any{}
		case "tools/call":
			if !canRead || message.Params.Name != githubread.ToolName {
				failure = "GitHub reads require the worker's active request"
				break
			}
			text, err := githubread.Read(stream.context, s.launch.githubRead, message.Params.Arguments, s.launch.checkout, s.launch.directory, s.launch.hostDirs.Root)
			if err != nil {
				text = err.Error()
			}
			result = map[string]any{"content": []any{map[string]string{"type": "text", "text": text}}, "isError": err != nil}
		default:
			failure = "unsupported MCP method"
		}
	}
	response := map[string]any{"jsonrpc": "2.0", "id": message.ID}
	if failure == "" {
		response["result"] = result
	} else {
		response["error"] = map[string]any{"code": -32601, "message": failure}
	}
	return stream.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": map[string]any{"mcp_response": response}}})
}

func (s *Session) acceptsServers(servers []json.RawMessage) bool {
	if len(s.launch.githubRead) == 0 {
		return len(servers) == 0
	}
	var server struct{ Name, Status string }
	return len(servers) == 1 && json.Unmarshal(servers[0], &server) == nil && server.Name == githubServer && server.Status == "connected"
}
