# Deliver finished requests to the coordinating agent

**Status: accepted on December 3, 2026.**

A coordinating agent in a Claude conversation learns about a reply only when it asks for one request by its ID. A reply to a request the user sent from the TUI, or one that arrives while the agent waits for nothing, stays unread until the user prompts the agent. The project owner wants a worker's reply to wake the coordinating agent without any input.

## Decision

The project owner decided on December 3, 2026:

1. **A blocking wait for any reply.** The CLI gets a wait for any reply. It returns once a finished request of the calling conversation's workers is undelivered, prints every such request in the format of `wait`, one per line, and exits. The coordinating agent runs it as a background command; Claude Code wakes the conversation when it exits, and the agent starts it again. A conversation without workers gets an error at once. Two waits of the same conversation may run; each request is still delivered once.
2. **What is delivered.** Requests that finished — completed, failed, a startup failure, canceled, or interrupted by a service restart — whoever sent them, the coordinating agent or the user from the TUI. Pending approvals and worker questions are not delivered: the user decides them in the TUI.
3. **Delivered once, persisted.** Each request records whether it was delivered. A wait, `wait REQUEST_ID` and `status` on a finished request set it. A request that finishes while no one waits stays undelivered, also across a service restart. Requests that finished before this decision count as delivered. The user's read state in the TUI stays separate.
4. **Worker owner.** The CLI passes the Claude session it was called from. The conversation that started a worker or last sent it a request owns it; a request from another conversation takes the worker over, together with its undelivered requests. A worker no Claude conversation has addressed has no owner and nothing is delivered for it.
5. **Shared service only.** Sessions started through MCP are not covered: the CLI cannot reach them (ADR 0006), and an MCP tool that waits blocks the conversation.
6. **Channels are the target.** Once Claude Code accepts channel notifications from this server without a development flag and in the desktop app, the session's MCP process sends the same delivery as `notifications/claude/channel`. Ownership and delivery in the core stay unchanged; only the transport is added, and sessions are covered then.

## Considered options

- **Claude Code channels now.** The clean push path, but a research preview on December 3, 2026: only allowlisted plugins register, a custom server needs `--dangerously-load-development-channels` on every CLI start, and no switch was found for the desktop app.
- **The desktop app's messaging socket.** Claude Code gives Bash `CLAUDE_CODE_MESSAGING_SOCKET` and a token, apparently for messages between conversations. Undocumented, so rejected.
- **A sequence cursor per event.** Rejected for the persisted delivery flag: the agent remembers nothing, and nothing is lost across restarts.
- **Waiting into a session through the CLI.** Rejected: it would weaken ADR 0006's rule that only the owning conversation addresses a session's workers.

## Consequences

- Ownership is a routing guarantee under one OS account, not a security boundary, as in ADR 0006: a process that reads another conversation's session ID can receive its deliveries.
- Owner IDs reach only the TUI, through `/snapshot` on its socket. The coordinator socket serves no snapshot and its worker list omits owners, so a coordinating agent does not learn the IDs of other conversations. A process of the same OS account can still read them from the state directory.
- Coordinating agents that use MCP sessions are not woken until channels are available.
- `mcp --shared` reads the Claude session once, when its process starts. If the conversation gets a new session while the process keeps running, for example after `/clear`, requests through it still name the previous owner. The project owner accepted this documented limit on December 3, 2026: an MCP tool call does not carry the caller's session, the CLI reads it on every call, and channels will give MCP its own path.

## Follow-up on December 6, 2026

Codex threads can own workers on the same terms as Claude conversations. The CLI uses `CODEX_THREAD_ID` when supplied. SHA-256 with a Codex-specific prefix produces a short ID in the existing format. Claude hashes stay unchanged. Requests carry the derived ID and a display label. For Codex, the label includes the directory when available and eight characters of the hash to distinguish chats there. The working directory never determines ownership.

Either runtime can be launched from the other and inherit its environment. With both IDs present there is no reliable way to identify the caller from those IDs. A shared client in this case behaves like any unidentified caller. Clear the parent's ID before launching the nested runtime. No history is reattributed during recovery. Follow-ups still transfer ownership and undelivered replies, independent reviewers inherit the writer's owner, and a transfer stops an active correction loop.

Both MCP modes use the launch environment. A private MCP server with a recognized Codex thread resumes its locked session directory under the same rules as [ADR 0006](0006-session-owned-services.md). An explicit session still takes precedence, and an unidentified private launch gets its own random session. Private workers remain unreachable from the CLI, including through `wait --any`. A shared MCP process cannot follow a later thread switch. Codex wake-up behavior depends on its client.

## Follow-up on December 9, 2026

A wait can also return when a worker asks a structured question. The CLI and MCP return each pending question once per conversation without delivering the request. The private MCP session receives these events through `wait_for_reply`. The user and the coordinating agent can answer on the same request, and the service records the first answer and its source. In the shared service the coordinating agent can answer questions from its own or unowned workers. The TUI decides approvals, handles secret questions, and lets the user decline questions.

## Follow-up on December 11, 2026

A delivery is confirmed by its receiver (control centre, ticket 01). Decision 3, "delivered once", gave a request to the wait that received it: a wait killed before it printed lost the request, and so did a stall or a question, which reached a conversation once without a confirmation. Now `wait --any` returns a delivery bundle: the finished requests, questions and stalls not yet confirmed, under one random bundle ID. Only the receiver confirms it, by passing the ID back on its next call (`wait --any --ack ID`); until then every wait returns the same bundle again, marked repeat. A request counts as delivered when its bundle is confirmed, not when it is sent. The service keeps unconfirmed bundles in its state directory and the confirmed IDs for 7 days, so a restart, a resumed private session or a repeated ack changes nothing. Two waits of one conversation may both get the same bundle; no result is in two bundles of one owner.

Single waits (`wait REQUEST_ID`, `wait_for_reply`) and `status` still deliver a finished request on read. A question or stall they return carries an ack ID and comes back until it is confirmed; the confirmation per question and per stall episode is shared with bundles.

The sequence cursor rejected above stays rejected: a bundle ID needs the agent to pass back only the last ID it received, not a position in a stream. Clients without bundles keep decision 3: the service delivers on send for them, and a new client against an older service works as before and names the update.

A wait can cover one run (control centre, ticket 02): `wait --run LABEL [--until-quiescent]` and the MCP tool `wait_for_run` return a delivery bundle of the conversation's workers with that run label, with their reviewers and verifiers, as compact entries, until the run is quiescent if asked. It is a route of its own, so an older service refuses it and the client names the update. Finished requests that end close together are held for a debounce (20 seconds sent by this build's clients, 0 as the service default for older clients); questions, stalls, rate limits and failures are never held.

Point 5 changes for private sessions: a private MCP session now waits through `wait_for_run`, which covers all of its workers under the session's ID. We accept the cost named there: the call blocks the conversation until it returns. A coordinating agent that wants to keep talking sets timeout_seconds, or waits in the shared service from a background command.

## Follow-up on December 13, 2026

Clients without bundles no longer keep decision 3 (ticket 52). The service refuses a wait for any reply, a wait on one request (also `--reply`) and a wait on several requests when the client does not say it confirms (`confirm`), and tells the client to load the current build; it marks nothing delivered or confirmed for such a wait. A wait for a run takes no `confirm` and sends events in bundles. An empty return, including a timeout with no events, has no bundle ID. Bundle delivery of a result, question or stall requires an ack. Targeted waits, `status` and the answer of `restart_request` still deliver a finished request on read, including in private sessions. The result remains readable by ID. A repeat carries the same entries under the original bundle ID, except questions and stalls confirmed by a single wait's ack. The owner decided it: he is the only user, and a conversation whose MCP server predates bundles reconnects or restarts first.

## Follow-up accepted on December 21, 2026

A caller can exit before it receives a targeted response. A different conversation can also read a finished request by ID. Neither event should consume the owner's automatic delivery. This supersedes delivery on read and on restart in the earlier decisions.

Structured waits on one or several IDs now use the same persisted acknowledgment records as questions and stalls. Save the ID and event set before responding. Reuse the ID for the same owner and outstanding events. Only an explicit ack delivers a result. The receiver can confirm on its next wait or separately with `ack ACK_ID` or `ack_delivery`. Keep open result IDs until confirmed, confirmed IDs for seven days and unconfirmed targeted question or stall IDs for seven days. If removing a confirmed bundle file fails, retain its confirmed ID until the file can be removed. Historical results keep their delivery state.

A shared result requires the same nonempty current owner at issue and confirmation. A private service uses its session ID. An earlier owner's confirmation cannot consume the new owner's result. Targeted waits do not reserve results against bundles. Keep already issued bundles and their finished entries fixed, trimming only confirmed questions and stalls. Receivers deduplicate by request ID and confirm overlapping IDs independently.

Status, text replies and targeted timeout status reads never issue or confirm a result ID. A text wait can still confirm earlier events explicitly and report a stall. Restart leaves the canceled request pending. Waits withhold it until handover ends. Its restarted_as link identifies the successor after a lost response. A service restart repairs a missing link and closure only for a verified activated successor, including the Git owner of an adopted writer worktree. Uncertain history is reported and kept for inspection. Recovery never starts a replacement worker.

The previous confirm flag alone cannot distinguish these contracts. Coordinator clients use versioned routes for status, text, waits, confirmation and restart, with no fallback. Services still accept earlier status reads and compatible bundle waits, and refuse legacy targeted waits and coordinator restarts before any effect. The TUI keeps its non-delivering routes. See [Confirm receipt](../coordinating-agent.md#confirm-receipt).
