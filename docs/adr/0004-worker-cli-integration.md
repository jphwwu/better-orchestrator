# Integrate workers through their CLIs first

The initial integration for each worker uses its provider’s stable CLI options. At the time of the decision, both Copilot’s ACP mode and the Codex app server were experimental. ACP is planned as a second integration.

For Stage 1 Codex workers, [ADR 0005](0005-codex-app-server.md) supersedes this choice to support one-time approvals in the TUI.

For OpenCode, [ADR 0007](0007-opencode-acp.md) adopts ACP as its first integration.
