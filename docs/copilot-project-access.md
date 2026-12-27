# Copilot CLI project access on macOS

Use the [project access guide](worktree-commands.md#project-access) for the supported release and trust boundary. **1.0.129 remains blocked for both roles in project-only mode.** The installed release is checked again on every open. A successful ordinary start gives no assurance about project-only access.

## What the offline checks prove

The tables describe the service with a **fake** CLI reporting 1.0.129. The production version check stops it before ACP. Only the test backend can exercise the subsequent checks for this release. The fake uses synthetic markers in a linked checkout, another worktree, shared Git metadata and two successive read paths. On resume the second path replaces the first. The tests inspect the exchanged messages and the reason for each refusal.

### Read-only worker

| Allowed in the fixture | Refused by the service | Still unverified on the real CLI |
| --- | --- | --- |
| Read the checkout, shared Git marker and current read path | Edit any of those files, read a foreign worktree or reuse a revoked read path | Whether native file tools enforce every denial without asking the service |
| Open and load with isolated settings | Use user imports, a read path that failed revalidation, or an escaping link before a follow-up | Native instruction loading, inherited machine settings and links changed during a turn |
| Receive a task with the required policy | Open with wider network or file grants, any external MCP server or an unidentified connection | Actual network denial for repository hooks and absence of unreported MCP connections |

### Writing worker

| Allowed in the fixture | Refused by the service | Still unverified on the real CLI |
| --- | --- | --- |
| Read those same markers, edit the assigned checkout and stage through the Git broker | Edit shared Git metadata or the extra read path, push through the broker, read a foreign worktree or reuse a revoked read path | Native file tools, builds and commands, including direct writes to Git metadata |
| Open and load with isolated settings and the service's Git tool | Use user imports, an unvalidated read path, an escaping link before a follow-up or a Git connection for a different session | Native instruction loading, inherited machine settings, link changes during a turn and broker behavior after resume |
| Receive a task with the required policy | Open with wider network or file grants, an external MCP server or an unidentified connection | Actual local and outbound network denial for commands and hooks, and absence of unreported MCP connections |

For either role, a release mismatch at initialization, `allow_all`, a missing or interrupted policy answer or a model answering the probe stops the request before the task. The local `/sandbox policy` probe is distinct from the task. Once a verified fake session receives a task, a refused tool call blocks that operation.

Run the offline checks on macOS with `go test -count=1 -run '^TestProjectOnlyCandidate' ./internal/copilot`. Ordinary starts and loads are controls. Before considering support, repeat the positive and negative cases with the exact native release, an isolated service, state and Copilot home, synthetic data and a separately approved total credit budget. Keep each skipped or unattempted operation marked unverified.
