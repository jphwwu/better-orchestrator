package claudecode

import (
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Describe says what a Claude Code worker offers. The version does not
// change anything Better Orchestrator relies on (it accepts 2.1.332 and later
// 2.1 patches, and refuses the rest at its start). Send now of a read-only
// worker depends on the machine: only a worker with dependency caches gets
// the control stream that takes a message into a running turn. Whether a
// cancel ended the session is observed at the first cancel
// (worker.StopObserver); until then the design says it stays.
func (b Backend) Describe(_ string, role worker.Role, host worker.Host) worker.Capabilities {
	keeps := worker.Yes("the next request resumes the same session; a stop before the model produced its first message opens a new one with excerpts, and the first cancel confirms it")
	return worker.Capabilities{
		SendNow:            sendNowCapability(role, host),
		InterruptAndSend:   keeps,
		CancelKeepsSession: keeps,
		Questions:          worker.No("Claude Code has no structured questions; the worker asks in its reply"),
		Approvals:          worker.AskApprovals(role),
		SimulatorTests:     worker.SimulatorTestsOfCodexWriters(false, role),
		TestDatabase:       worker.TestDatabase(role),
		Network:            networkCapability(role),
		MCPServers:         worker.NoStartOptionFor("MCP servers", "a Claude Code worker starts with --strict-mcp-config and can use only the service's requested GitHub read tool"),
		Skills:             worker.NoStartOptionFor("skills", "a Claude Code worker starts restricted, with a fixed tool list and slash commands disabled"),
	}
}

// sendNowCapability is whether a message can reach a running turn. A
// read-only worker without dependency caches gets its task as plain text
// and cannot take one (refuseSendNow says the same once the session runs).
func sendNowCapability(role worker.Role, host worker.Host) worker.Capability {
	if role != worker.Writing && len(sandbox.DependencyCaches(host.StateDirectories)) == 0 {
		return worker.No(plainTextTask)
	}
	return worker.Yes("the message goes to Claude Code's stream-json input while the turn runs")
}

func networkCapability(role worker.Role) worker.Capability {
	if role != worker.Writing {
		return worker.No("a read-only worker has no tool that reaches the network")
	}
	return worker.Yes("a command that visibly needs the network asks for an approval (ask_approvals); the host sandbox has no network")
}
