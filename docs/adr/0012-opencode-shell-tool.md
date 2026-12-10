# OpenCode gets the results of commands it did not run as the calls' own

**Status: accepted on December 10, 2026.** Ticket 09 of the work day feedback of December 10, 2026.

Better Orchestrator gives an OpenCode 2.5 worker with a shell one MCP tool of its own, `shell` of the server `better_orchestrator` (the model sees `better_orchestrator_shell`). Its call runs the command the way OpenCode's own shell permission requests are routed (ADR 0009): in the host sandbox, through the Git broker, or, for a read-only worker, as a dependency cache command in the read-only host sandbox. The result, with the real exit code, is the tool call's own result. A command that needs the user's approval does not run; the result sends the model to OpenCode's own `shell` tool, which keeps today's path with the approval, the host sandbox run before it and the follow-up prompt. OpenCode 2.4 keeps today's path for every command, and the worker's first request shows a note saying so.

Today's path answered OpenCode's permission request with `reject` and gave the result in a follow-up prompt. OpenCode treats a rejected permission as a declined call: it interrupts every other call of the same step ("Tool execution interrupted") and ends the prompt as `cancelled`. A model that starts a test, a build and a read at once lost two of three results and needed a second turn (feedback log, lines 689 to 727).

## Evidence

Checked on December 10, 2026 against the installed OpenCode 2.5.1 (`opencode acp`) with a scripted OpenAI-compatible provider and a step of three calls:

- **Today's path:** two `shell` calls, both answered with `reject`. The provider received "The user declined this tool call" for the first and "Tool execution interrupted" for the second, the prompt ended with `stopReason: cancelled`, and the provider got two requests.
- **Shell tool:** two `better_orchestrator_shell` calls (exit code 0 and 127) and a sibling. The provider received all three results, no follow-up prompt was needed, and the prompt ended with `end_turn` after three provider requests. No permission request reached the client for the MCP tool.

What does not work in OpenCode 2.5.1, read from its bundled code:

- The ACP permission reply carries only `once`, `always` or `reject`, no message or result.
- A reject with feedback (`CorrectedError`), which OpenCode treats as an ordinary tool error, is only reachable through OpenCode's HTTP server; `opencode acp` starts it with a random internal password that the client never learns.
- OpenCode never calls the ACP terminal methods, also with `terminal` advertised.
- ACP `mcpServers` accept only `stdio` and `http` (`agentCapabilities.mcpCapabilities: {"http": true, "sse": false}`); MCP over ACP (`type: "acp"`) is refused. A `stdio` server would run inside the worker's sandbox and need a socket to the service.

OpenCode calls an MCP tool after its permission rule for the tool's name (`better_orchestrator_shell`: allow); the policy `mcp.use` of other servers stays `deny` (OpenCode applies the last matching policy). It does not repeat an MCP call whose answer was lost, except after the error code -32020, which the tool never sends. After a run, the worker's runtime directory (and a read-only worker's profile with its database) holds neither the server's address nor its token (`expectNoShellToolSecret` in the installed OpenCode tests); whether OpenCode keeps them in memory where an approved command could read them was not checked.

## Security

- **The channel.** The tool listens on a random loopback port, one per worker, with a random 32-byte bearer token compared in constant time. The token reaches OpenCode only in `session/new` or `session/resume` over the ACP pipe. Better Orchestrator writes it into no file, argument or environment variable, and the integration tests found it in no file of the worker's runtime directory or profile after a run. A request that names an `Origin` (a web page) is refused before the token is checked, and a call must carry the worker's OpenCode session ID. The sandbox profiles are unchanged: the control sockets of the service and the TUI stay denied.
- **What a call can do.** Only what OpenCode's own shell permission requests already do without asking: one run in the host sandbox (no network, reads limited as in ADR 0009), a Git broker command on the own branch, a dependency cache command of a read-only worker. A command that needs an approval never runs through the tool, so no grant, no Allow once and no network is reachable through it.
- **Who can call it.** The host sandbox and the Git broker have no network and cannot reach the port. A command OpenCode runs itself after an approval has the network but, as far as tested, not the token; with it, it would gain only what the tool allows.
- **Lifetime.** A call ending (OpenCode stopped waiting or exited) stops its command; the end of the prompt and cancellation stop it too, and the session's end fails every pending call. A call that arrives after a cancel, until OpenCode answered the canceled prompt, runs nothing. Each call carries the request it arrived in, so a call of the canceled request that reaches the session only after the cancel, also one that waited for it while the next request started, is refused and runs nothing. The server lives as long as the OpenCode process: a session kept after a cancel goes on with it, and it closes when the process ends. Each call runs its command at most once and is answered once.

## Consequences

- A step keeps every sibling call, and the turn goes on without a resume message.
- The tool's result is ordinary tool output, without the quoting and the label of the follow-up prompt.
- A command the host sandbox denied something in keeps its first result. With approvals enabled the result says how to run it with the network: OpenCode's own `shell`. Its permission request then opens the host sandbox denial at once from that first run, without running the command a second time. Only the next native shell request may reuse the run, within two minutes and with no other call of the tool in between; any later request runs the command again. Declining that approval gives the model one line saying the tool's result stands, not the result again. OpenCode still declines its own call, which ends the other calls of that step: ACP offers no other answer.
- The request history shows the call as the command it ran, with the result and exit code of the run, matched to OpenCode's tool call by command and directory. Two identical commands in one step can show each other's results in the history; this is display only, the model gets each result over its own call.
- OpenCode's own `shell` stays for commands that need an approval and for background commands; a model may still use it for others, which then take today's path.
- OpenCode 2.4 keeps today's path. The route is on only for OpenCode 2.5 releases that advertise `mcpCapabilities.http`.

## Considered Options

- Keep the follow-up prompt and ask the model to avoid batches: rejected, the model cannot know which commands Better Orchestrator runs.
- Answer `once` and let OpenCode run the command in its own sandbox: rejected, that sandbox has the network (ADR 0009).
- Replace OpenCode's `shell` entirely: rejected for now, commands that need an approval or run in the background still need OpenCode's own tool and its permission request.
