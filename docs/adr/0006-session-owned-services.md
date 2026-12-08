# Give each coordinating session its own service

**Status: accepted.** The worker identity spec records the agreed session identity and ownership rules.

The project owner wants to use Better Orchestrator in daily work with several Claude sessions at once. Each session must start its own service, and the workers it starts must belong only to that session. Starting `serve` in one terminal and the TUI in another was too cumbersome.

## Decision

- **The MCP process hosts the session.** A desktop app starts one stdio MCP process per conversation. `better-orchestrator mcp` now runs the orchestrator core inside that process. Its state lives in `sessions/<session-id>/` under the state directory, with its own history, worktrees, and lock.
- **No coordinator socket for a session.** A session service opens only a TUI socket. The MCP connection that created the session is its only coordinating agent. Another session, the CLI, and the shared service cannot start, address, or cancel its workers.
- **Identity comes from the Claude session.** Better Orchestrator hashes the `CLAUDE_CODE_SESSION_ID` that Claude Code supplies when starting the MCP process. Explicit Claude resume restores the same identity after the original process exits. A chosen `--session` ID or `BETTER_ORCHESTRATOR_SESSION` takes precedence, and launches without any of these values get a random ID. The session lock rejects a second running owner.
- **The session ends with its conversation.** When the desktop app closes the MCP connection, the service stops its workers and removes its socket. Its history stays on disk. Pass `--session ID` (or `BETTER_ORCHESTRATOR_SESSION`) to resume a named session.
- **One TUI for all sessions.** `better-orchestrator` without a command opens the TUI. It discovers running sessions and the shared service, shows one tab per session, and marks pending approvals in other tabs. `tui --session ID` opens a session first. `tui --repo PATH` limits the view to the workers of one Git repository and its worktrees, and F12 switches to all repositories. The MCP tool `session_info` returns that command, scoped to the session's repository.
- **The shared service remains for the CLI.** `serve` keeps its previous behavior in the state directory root. CLI commands start it in the background on first use. `mcp --shared` connects an MCP client to it.

## Consequences

- Isolation between sessions is a routing guarantee under one OS account, not a security boundary against programs running as the user. The trust boundary in decision 18 still applies.
- Session workers stop when the desktop app closes the conversation. Recovery after a resumed session follows the existing interrupted-request rules.
- Agents that use the CLI share the shared service. Isolated sessions require MCP.

The [December 6 follow-up to ADR 0010](0010-deliver-replies-to-the-coordinating-agent.md#follow-up-on-december-6-2026) extends automatic private session identity to Codex threads. Explicit IDs, the single-owner lock, and the separate TUI socket retain their original roles.
