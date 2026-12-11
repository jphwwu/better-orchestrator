package codex

import "github.com/jphwwu/better-orchestrator/internal/worker"

// Describe says what a Codex worker offers. Nothing here depends on the
// Codex version or on the machine, and nothing needs an open session: the
// App Server takes a message into a running turn (steering) and keeps its
// thread when a turn is interrupted. A stop it does not answer in time
// retires the session; the worker then opens a new one with excerpts.
func (b *Backend) Describe(_ string, role worker.Role, _ worker.Host) worker.Capabilities {
	keeps := worker.Yes("the turn is interrupted over the App Server and the thread stays open for the next request")
	return worker.Capabilities{
		SendNow:            worker.Yes("the App Server takes a message into the running turn"),
		InterruptAndSend:   keeps,
		CancelKeepsSession: keeps,
		Questions:          worker.Yes(""),
		Approvals:          worker.AskApprovals(role),
		SimulatorTests:     worker.SimulatorTestsOfCodexWriters(true, role),
		TestDatabase:       worker.TestDatabase(role),
		Network:            worker.No("the Codex sandbox has no network and an escalation to leave it is declined"),
		MCPServers:         worker.NoStartOptionFor("MCP servers", "a Codex worker gets those of the Codex configuration it runs with"),
		Skills:             worker.NoStartOptionFor("skills", "a Codex worker gets those of the Codex configuration it runs with"),
	}
}
