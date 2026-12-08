# Use Codex App Server over stdio for Stage 1

The Stage 1 prototype connects directly to Codex workers with `codex app-server` over stdio. The orchestrator owns the connection so the TUI can show a pending command and return the user’s one-time approval or denial. The original CLI choice, `codex exec --json`, exposes no channel for that reply. [Original worker integration decision](0004-worker-cli-integration.md) · [Runtime comparison](../codex-worker-approvals.md#observed-on-the-installed-build)

For acceptance, have a worker request the same command twice in one turn, with both calls requiring approval. Approve the first and deny the second. Verify that two distinct prompts appear, only the first command runs, and the worker receives the denial and can continue.

Revisit production adoption before release. At the time of this decision, OpenAI described App Server as experimental and unsupported for production workloads. [OpenAI support status](https://learn.chatgpt.com/docs/mcp-server)
