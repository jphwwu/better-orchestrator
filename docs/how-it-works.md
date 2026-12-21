# How it works

A [worker](../GLOSSARY.md#roles) is a local coding agent given a task by a [coordinating agent](../GLOSSARY.md#roles), the agent you talk to. Better Orchestrator connects them and lets you supervise their conversation.

Three abbreviations in the diagram: the CLI (command-line interface) is the set of commands you type, the TUI (terminal user interface) is the screen you watch, and MCP (Model Context Protocol) is how an agent calls tools. Programs on your Mac talk to each other over standard input and output (stdio).

![The TUI groups local workers by conversation and shows the selected worker's task and output](images/watch.png)

```text
Coordinating agent -- MCP over stdio --> private session service
        |                                    ^
        +-- CLI --> shared service           | local socket / HTTP
                         ^                   |
                         +------ TUI --------+
                            service -- stdio --> worker runtime
```

## One program and its interfaces

One Go program, [`cmd/better-orchestrator`](../cmd/better-orchestrator), runs as service, command-line interface (CLI), MCP server, or terminal user interface (TUI). The TUI is the text screen you use to watch workers; it uses Bubble Tea to handle terminal input and display consistently. [ADR 0001](adr/0001-go-and-bubble-tea.md)

[Model Context Protocol (MCP)](../GLOSSARY.md#integrations) is the tool protocol a coordinating agent uses; it talks over standard input and output (stdio), the streams connecting a parent process to its child. The official Go SDK implements MCP, the primary agent interface; the CLI exposes the same core operations for agents with shell access. [ADR 0002](adr/0002-mcp-and-cli.md), [MCP package](../internal/mcptools)

A private [session](../GLOSSARY.md#roles) belongs to one coordinating conversation and its MCP process; other sessions and the CLI cannot address its workers. The shared service instead accepts CLI calls and shared MCP clients. This keeps simultaneous conversations separate without requiring a separately started service for each. [ADR 0006](adr/0006-session-owned-services.md)

The TUI and CLI send HTTP requests through a Unix socket, a local operating-system endpoint, in the state directory. This REST-like interface is for the same user only: it opens no network port and is not a public REST API. [Local transport](../internal/local), [ADR 0006](adr/0006-session-owned-services.md)

## Workers

A [worker runtime](../GLOSSARY.md#roles) is the local coding agent program executing requests. Codex connects through its App Server, a child process offering JSON-RPC (JavaScript Object Notation Remote Procedure Call) over stdio; that two-way connection supports live events and permission decisions. [ADR 0005](adr/0005-codex-app-server.md)

OpenCode uses [Agent Client Protocol (ACP)](../GLOSSARY.md#integrations) over stdio for updates, cancellation and permission callbacks. Claude Code runs `claude --print` and streams JSON events. [ADR 0007](adr/0007-opencode-acp.md), [Claude adapter](../internal/claudecode)

The service reads structured event streams instead of terminal screens so it can present common expandable steps without interpreting screen contents or sending keystrokes. [ADR 0003](adr/0003-worker-event-streams.md)

The TUI shows provider-supplied thinking between tool steps, collapsed by default. This can be a summary or a block the provider has hidden. Each block keeps up to 64 KiB of text. Longer blocks keep their end and report how many bytes were cut. Thinking survives service restarts and counts as model activity. The TUI alone displays this history.

A writing worker receives a [worktree](../GLOSSARY.md#roles), a separate checkout on its own branch, so concurrent changes stay apart. The [Git broker](../GLOSSARY.md#conversations-and-history) validates and runs its staging and commits. The [host sandbox](../GLOSSARY.md#conversations-and-history) runs eligible OpenCode and Claude Code commands without network and with restricted file access; Codex uses its own sandbox. [Worktree commands](worktree-commands.md), [ADR 0009](adr/0009-network-boundary-for-worker-commands.md)

An [approval](../GLOSSARY.md#conversations-and-history) is the user's permission for one elevated step. Workers do not ask for approvals by default: blocked steps are declined and reported, so work does not wait unnoticed; writing workers can opt in. [ADR 0011](adr/0011-workers-do-not-ask-by-default.md)

## State and restart

The state directory defaults to `~/.better-orchestrator`; `BETTER_ORCHESTRATOR_STATE_DIR` changes it. It holds [worker records and request history](coordinating-agent.md#worker-records-and-rollback) (`worker.*.json` and `request_*.json`), settings, the local sockets (`coordinator.sock`, `tui.sock`), `service.pid`, the shared service log (`service.log`, empty while nothing goes wrong) and the writing workers' worktrees under `worktrees/`. History and settings survive a restart; sockets belong to running services, and interrupted requests may need retrying. Private sessions keep their own history under `sessions/`. `BETTER_ORCHESTRATOR_NO_ALERTS`, set to any value, keeps a service from showing macOS notifications and playing worker sounds; the integration tests set it, because each of their services reads its own preferences. `BETTER_ORCHESTRATOR_NO_SIGNIN_CHECK`, set to any value, keeps the service from checking a runtime's sign-in before a start; the integration tests set it, because their fixture runtimes answer no sign-in question. After a push to `main`, `scripts/update-service.sh` in the main checkout rebuilds the binary and restarts the shared service once no worker is busy. [Local package](../internal/local), [session decision](adr/0006-session-owned-services.md), [reference](reference.md#use-the-cli-and-the-shared-service)

[Storage evaluation](sqlite-state-evaluation.md) compares the current JSON history with an isolated SQLite prototype.
