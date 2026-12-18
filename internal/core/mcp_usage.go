package core

import "slices"

// MCPServerUse is how often a request called the tools of one MCP server.
// Calls and Failed are absent when the runtime's steps do not name the
// server: 0 would read as "never called", which nobody knows then.
type MCPServerUse struct {
	Server string `json:"server"`
	// Attributable says whether the runtime's steps name the server, so that
	// Calls and Failed are known.
	Attributable bool `json:"attributable"`
	Calls        *int `json:"calls,omitempty"`
	// Failed counts the calls that ended failed.
	Failed *int `json:"failed,omitempty"`
	// Reason says why the calls cannot be counted.
	Reason string `json:"reason,omitempty"`
}

// CallCount and FailedCount are the counts, 0 when not attributable.
func (u MCPServerUse) CallCount() int {
	if u.Calls == nil {
		return 0
	}
	return *u.Calls
}

func (u MCPServerUse) FailedCount() int {
	if u.Failed == nil {
		return 0
	}
	return *u.Failed
}

const (
	openCodeUnattributable = "OpenCode steps do not name the MCP server"
	copilotUnattributable  = "no step of this request matched an imported server's tool title, so Copilot CLI's tool naming could not be confirmed"
)

// MCPUsage counts the request's MCP tool calls per server, for the servers
// its runtime named on the step (ToolGroup.MCPServer). Every selected server
// is listed in the order of the selection; other servers that were called
// follow by name. A selected server nobody called has 0 calls where the
// runtime names the servers (Codex, Claude Code, and Copilot CLI once a step
// of the request matched an imported server); for OpenCode, and for Copilot
// CLI without a match, it is not attributable and carries no count.
func (r Request) MCPUsage(selected []string, runtime Runtime) []MCPServerUse {
	named := slices.ContainsFunc(r.ToolGroups, func(group ToolGroup) bool { return group.MCPServer != "" })
	reason := ""
	switch {
	case runtime == RuntimeOpenCode:
		reason = openCodeUnattributable
	case runtime == RuntimeCopilot && !named:
		reason = copilotUnattributable
	}

	var uses []MCPServerUse
	use := func(server string) *MCPServerUse {
		for i := range uses {
			if uses[i].Server == server {
				return &uses[i]
			}
		}
		uses = append(uses, MCPServerUse{Server: server, Attributable: true, Calls: new(int), Failed: new(int)})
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
		*counted.Calls++
		if group.Status == failed {
			*counted.Failed++
		}
	}
	slices.SortFunc(uses[listed:], func(a, b MCPServerUse) int {
		switch {
		case a.Server < b.Server:
			return -1
		case a.Server > b.Server:
			return 1
		}
		return 0
	})

	if reason != "" {
		// Only selected servers lack a count: a server a step named has one.
		for i := range uses[:listed] {
			if *uses[i].Calls == 0 {
				uses[i] = MCPServerUse{Server: uses[i].Server, Reason: reason}
			}
		}
	}

	return uses
}
