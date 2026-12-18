package runtime

type ToolUpdate struct {
	TurnID      string
	ItemID      string
	Kind        string
	Activity    string
	Call        string
	FullCommand string
	Status      string
	ExitCode    *int
	Output      *string
	Delta       string
	// Refusal is why the runtime refused the step without asking the user,
	// when it did. It is empty for a step the runtime did not refuse.
	Refusal string

	// MCPServer is the MCP server a tool call went to, when the runtime
	// names it.
	MCPServer string

	Directory  string
	Background bool
	// OwnHeavySlot marks a command the service ran itself with a
	// heavy-command slot of its own, which counts only once.
	OwnHeavySlot bool
}
