# Workers do not ask by default

**Status: accepted on December 6, 2026.**

No worker asks the user for an approval unless it was started with `--ask-approvals` (MCP `ask_approvals`). Every runtime keeps its sandbox. A step that would have needed an approval, such as a command outside Codex's sandbox, network access, a simulator, a background command, a web fetch or a protected edit, is declined at once, and the worker reports in its reply what it could not do. The coordinating agent does that work itself before it merges: the full test suite, simulator runs, pushes. Worker questions, the runtime's own input forms, stay; they are not approvals.

The owner built Better Orchestrator to see what workers do, not to approve more, and did not notice when an approval waited. Codex workers under `on-request` asked for every test run that needs what their sandbox denies (in this repository `go test ./...`, whose sandbox and integration tests start `sandbox-exec` themselves), each request asked again, and a command grant or trusted commands only reran the command inside the sandbox, so the question gained nothing. `codex exec` with approval policy `never`, the owner's earlier Codex workflow, did the same work without asking. The coordinating agent runs in Claude Code's auto mode, where its classifier decides, so the steps a worker cannot do no longer wait for the owner. Workers also get safer: no approval lets one out of its sandbox.

`--ask-approvals` keeps today's behaviour for the rare work that needs a worker to leave its sandbox, such as simulator tests in an iOS project: Allow once, command grants, trusted commands and the fallback after a host sandbox denial (ADR 0009). ADR 0005 chose the App Server over `codex exec` partly for the approval channel; it stays for such workers, and the App Server is still needed for live events, steering, model changes and the conversation in the TUI.

## Considered Options

- Keep approvals and announce a waiting one clearly (a macOS notification, or waking the coordinating agent as for replies, ADR 0010): rejected, it keeps the work with the owner.
- An automatic mode in which a model decides approvals: rejected for now, a large build that lets one model give another network or access outside its worktree without the owner noticing a mistake.
