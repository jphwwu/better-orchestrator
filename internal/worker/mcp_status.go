package worker

// MCPServerStatus contains a server name and its known connection state.
// Detail is service-authored and never contains a server's response.
type MCPServerStatus struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

// MCPServerStatusSource provides the latest known MCP state of a session.
type MCPServerStatusSource interface {
	MCPServerStatuses() []MCPServerStatus
}
