package worker

// Support says whether a backend offers something.
type Support string

const (
	Supported   Support = "supported"
	Unsupported Support = "unsupported"
	// Unknown means no answer exists before a session is open or a cancel
	// ran; Capability.Reason says what it waits for.
	Unknown Support = "unknown"
)

// KnownAfterFirstRequest is the reason of a value only an open session knows.
const KnownAfterFirstRequest = "known after the first request"

// Capability is one thing a backend offers, with how it offers it or why it
// does not. Reason is empty for a plain yes.
type Capability struct {
	Support Support `json:"support"`
	Reason  string  `json:"reason,omitempty"`
}

// Yes is a supported capability; a reason says how or under what condition.
func Yes(reason string) Capability { return Capability{Support: Supported, Reason: reason} }

// No is an unsupported capability with its reason.
func No(reason string) Capability { return Capability{Support: Unsupported, Reason: reason} }

// Unclear is a capability only an open session knows.
func Unclear(reason string) Capability { return Capability{Support: Unknown, Reason: reason} }

// Refusal returns why the capability is not there, or "" when it is
// supported or not yet known. The start validators and the unavailability
// flags of list_workers refuse with it, so they never say more than the
// description does.
func (c Capability) Refusal() string {
	if c.Support == Unsupported {
		return c.Reason
	}
	return ""
}

// Capabilities is what a backend offers for one role and runtime version. It
// is the single source of the start validators, the unavailability flags of
// list_workers and the MCP tool runtime_capabilities.
type Capabilities struct {
	// SendNow is delivery now: a message into the running turn.
	SendNow Capability `json:"send_now"`
	// InterruptAndSend is delivery interrupt: stop the running request and
	// start the message at once, which needs a session that survives the stop.
	InterruptAndSend Capability `json:"interrupt_and_send"`
	// CancelKeepsSession is whether a cancel leaves the worker's runtime
	// session open for its next request.
	CancelKeepsSession Capability `json:"cancel_keeps_session"`
	// Questions is whether the worker can ask questions that the
	// coordinating agent or the user answers.
	Questions Capability `json:"questions"`
	// Approvals is whether the worker can ask the user for approvals
	// (start option ask_approvals).
	Approvals Capability `json:"approvals"`
	// SimulatorTests is the start option simulator_tests.
	SimulatorTests Capability `json:"simulator_tests"`
	// TestDatabase is the start options env_file and allow_localhost.
	TestDatabase Capability `json:"test_database"`
	// Network is whether the worker can reach the network at all.
	Network Capability `json:"network"`
	// MCPServers and Skills are whether a start can give the worker MCP
	// servers or skills.
	MCPServers Capability `json:"mcp_servers"`
	Skills     Capability `json:"skills"`
}

// Host is what the machine contributes to a description, apart from the
// runtime's version.
type Host struct {
	// StateDirectories are the service's state directories
	// (Descriptor.StateDirectories): the dependency caches that a read-only
	// worker's shell reads depend on them.
	StateDirectories []string
}

// Describer is implemented by a backend that describes what it offers.
// version is the output of the runtime's --version, or "" when it is not
// known. A backend never starts a session to find out more: a value only an
// open session knows is Unknown with KnownAfterFirstRequest. The mapping
// from version to capability lives in the backend, next to the code that
// depends on it.
type Describer interface {
	Describe(version string, role Role, host Host) Capabilities
}

// TestDatabase is the capability of the start options env_file and
// allow_localhost, which only a writer can use whatever its runtime: only
// commands the service runs itself get them.
func TestDatabase(role Role) Capability {
	if role != Writing {
		return No("env_file and allow_localhost apply only to writing workers; " +
			"a read-only worker runs no command of the service that could use them")
	}
	return Yes("")
}

// SimulatorTestsOfCodexWriters is the capability of the start option
// simulator_tests: only a Codex writer has the tool (ADR 0013).
func SimulatorTestsOfCodexWriters(codex bool, role Role) Capability {
	switch {
	case codex && role == Writing:
		return Yes("a tool runs the simulator tests that .better-orchestrator/simulator-tests lists in the base commit")
	case codex:
		return No("simulator_tests applies only to Codex writing workers: a read-only worker runs no tests")
	default:
		return No("simulator_tests applies only to Codex writing workers: " +
			"Claude Code and OpenCode reach the simulator through their own sandbox with an approval, and a read-only worker runs no tests")
	}
}

// AskApprovals is the capability of the start option ask_approvals: a
// writer can ask, a read-only worker never does.
func AskApprovals(role Role) Capability {
	if role != Writing {
		return No("a read-only worker never asks for approvals; what its sandbox blocks is declined and reported")
	}
	return Yes("only with the start option ask_approvals; the user decides in the TUI")
}

// ChosenMCPServers describes the start option mcp_servers.
func ChosenMCPServers(codex bool, defaults string) Capability {
	if codex {
		return Yes("mcp_servers selects named servers from the Codex configuration, plugins and codex_apps (the ChatGPT connectors); an empty list disables them all")
	}
	return No("mcp_servers applies only to Codex workers; " + defaults)
}

// NoStartOptionFor describes what a start cannot give a worker and what the runtime does instead.
func NoStartOptionFor(what, instead string) Capability {
	return No("Better Orchestrator has no start option for " + what + "; " + instead)
}
