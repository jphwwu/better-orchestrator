package core

import (
	"slices"
	"strings"
)

// MCPServerUse is how often a request called the tools of one MCP server.
// Calls and Failed are absent when the count is unknown.
type MCPServerUse struct {
	Server string `json:"server"`
	// Attributable says whether Calls and Failed are known.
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
	copilotUnattributable  = "no matching step or recorded MCP title coverage for this Copilot server"
	copilotAmbiguousTitles = "a Copilot tool title assigned to a longer server name could also belong to this server"
)

// MCPUsage counts the request's MCP tool calls per server, for the servers
// its runtime named on the step (ToolGroup.MCPServer). Every selected server
// is listed in the order of the selection; other servers that were called
// follow by name. A selected server with no matching step has 0 calls only
// when the request can determine that its runtime would have named it.
func (r Request) MCPUsage(selected []string, runtime Runtime) []MCPServerUse {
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

	for i := range uses[:listed] {
		entry := &uses[i]
		if *entry.Calls != 0 {
			continue
		}

		switch runtime {
		case RuntimeOpenCode:
			*entry = MCPServerUse{Server: entry.Server, Reason: openCodeUnattributable}
		case RuntimeCopilot:
			if reason := r.copilotUnknownCountReason(entry.Server, uses); reason != "" {
				*entry = MCPServerUse{Server: entry.Server, Reason: reason}
			}
		}
	}

	return uses
}

func (r Request) copilotUnknownCountReason(server string, uses []MCPServerUse) string {
	if !slices.Contains(r.MCPTitleCoverage, server) {
		return copilotUnattributable
	}

	// Longest-prefix attribution assigned the call to the longer name,
	// but the same title could name a tool on the shorter server.
	prefix := server + "-"
	for _, other := range uses {
		if other.CallCount() > 0 && strings.HasPrefix(other.Server, prefix) {
			return copilotAmbiguousTitles
		}
	}

	return ""
}
