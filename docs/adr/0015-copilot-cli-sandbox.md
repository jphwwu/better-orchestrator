# Copilot CLI workers run in Copilot's own sandbox

**Accepted for ticket #11, December 14, 2026.** Measured with Copilot CLI 1.0.125 on macOS 27.

Copilot CLI brings a sandbox for the commands it runs. Better Orchestrator treats it like Codex's: the runtime runs the commands, and the service decides the policy. It does not run Copilot's commands itself in the host sandbox of [ADR 0009](0009-network-boundary-for-worker-commands.md), because Copilot offers no way to hand a command's result back (an allowed request runs the command again, a refused one ends the turn).

Every Copilot process of a worker, also one that restores a session or only lists models, starts with `--sandbox` and a `settings.json` the service writes into the worker's own `COPILOT_HOME`.

- **Closed unless listed.** The policy lists what a worker reads and writes, per role. Copilot's defaults that open more are off: the writable working directory, the developer tool directories (they include credentials and the user's own caches), the GitHub login for `git` and `gh`, the Keychain and the bypass.
- **No network.** Outbound and local connections are off. There is no list of allowed hosts or URLs.
- **Git metadata is readable, never writable.** That covers the shared Git directory, the worktree's own Git folder and its `.git` pointer. Commits of writers go through a tool of the service (ticket #12), which is why MCP servers run outside the sandbox. No other MCP server starts.
- **Checked, not assumed.** Copilot drops settings it cannot use, runs commands under its defaults and does not tell its client. A value of the wrong type leaves a warning in its log, an unknown key or broken JSON leaves none, so the log cannot prove that a policy holds. The service therefore asks every session for `/sandbox policy` before its first prompt and compares the answer with what it wrote. Copilot answers the command itself, without a model call, credits or an entry in the stored session. A session whose answer differs does not open.
- **One answer per command.** When Copilot could not sandbox a command, it asked for the same command again with the same tool call ID and ran it unconfined once allowed. The second request for an ID is refused, whatever the first answer was.

The check reads text made for people, so it holds for the pinned release only. The pin refuses every other release, and the boundary test (`internal/copilot/sandbox_real_test.go`) belongs to every change of the pin.

[What a Copilot CLI worker may do](../worktree-commands.md#copilot-cli-workers)
