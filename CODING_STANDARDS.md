# Coding standards

Read during review. Each rule is a judgement call that no check in `scripts/check.sh` can make; gofmt, go vet and the tests cover the rest.

## Delivery between processes

When one process hands an event to another (the service streams worker attention to a TUI, a reply to a coordinating agent), the code decides who delivers on every path: the receiver exits, reads late, never answers, two receivers listen, or one side runs an older build. Each event reaches the user exactly once: never zero times, never twice. A confirmation comes from the receiver itself; a successful write, flush or channel send on the sender's side only means the bytes left. (Ticket 03 of the night-run findings needed two extra rounds for this.)

**Documented exception: stalls.** A stall episode is returned to a conversation at most once per owner, without a confirmation from the receiver (`internal/core/stall.go`, `returnStallLocked`); a client that exits before it reads the stall loses it. A stall nobody read stays visible in `status`, `ps` and `list_workers` while it lasts. The exception ends when stalls join the receiver confirmation of the control centre (ticket 01). Do not copy it for other events.

**Documented exception: set-aside workers.** The requests of a worker that a service start set aside (loaded closed because its records disagree or one of them cannot be read) are marked delivered without a receiver's confirmation (`internal/core/history_problems.go`, `setWorkerAside`), so no wait hands out a request the service did not restore. What they hold reaches the user through the history problems instead: `service.log`, `doctor` and the TUI header. Do not copy it for other events.

## Shortcuts keep the result

A shortcut that skips work (a log older than a delay, an unchanged file, a cached count) returns what the full computation would. Test the case the shortcut would drop: a skip by age lost the tab of a subagent that was still running (ticket 06).

## Bubble Tea models

`Update` and its helpers take the model by value and return it. Change `m` in its own statements before the `return`; inside the return expression (`return m, tea.Batch(m.recount())`) Go leaves the order of evaluation open.

## Tests and the user's service

Tests start their own services with their own `BETTER_ORCHESTRATOR_STATE_DIR`, so they never reach the shared service or `~/.better-orchestrator`. A test that starts a service outside `./integration` (whose `TestMain` sets `BETTER_ORCHESTRATOR_NO_ALERTS`) sets that variable too, so it plays no sound and shows no notification.
