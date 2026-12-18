package core

import "slices"

// MCPServerUse is how often a request called the tools of one MCP server.
type MCPServerUse struct {
	Server string `json:"server"`
	Calls  int    `json:"calls"`
	// Failed counts the calls that ended failed.
	Failed int `json:"failed"`
}

// MCPUsage counts the request's MCP tool calls per server, for the servers
// its runtime named on the step (ToolGroup.MCPServer). Every selected server
// is listed, with 0 when the worker never called it, in the order of the
// selection; other servers that were called follow by name. A runtime whose
// steps do not name the server contributes no calls.
func (r Request) MCPUsage(selected []string) []MCPServerUse {
	var uses []MCPServerUse
	use := func(server string) *MCPServerUse {
		for i := range uses {
			if uses[i].Server == server {
				return &uses[i]
			}
		}
		uses = append(uses, MCPServerUse{Server: server})
		return &uses[len(uses)-1]
	}

	for _, server := range selected {
		use(server)
	}
	listed := len(uses)
	for _, group := range r.ToolGroups {
		if group.MCPServer == "" {
			continue
		}
		counted := use(group.MCPServer)
		counted.Calls++
		if group.Status == failed {
			counted.Failed++
		}
	}
	slices.SortFunc(uses[min(listed, len(uses)):], func(a, b MCPServerUse) int {
		switch {
		case a.Server < b.Server:
			return -1
		case a.Server > b.Server:
			return 1
		}
		return 0
	})

	return uses
}
