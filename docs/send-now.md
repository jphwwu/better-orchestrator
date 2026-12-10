# Send now

Send now gives a working worker a message without stopping it. The message goes into the turn the worker is running, the runtime reads it at its next step, and the request goes on. It is the third delivery mode beside `queue` (the default, which waits behind the running request) and `interrupt` (which stops the running request and starts the message at once).

- CLI: `submit WORKER_ID --task TEXT --now` (`--now` and `--interrupt` exclude each other)
- MCP: `submit_request` with `delivery` set to `now`
- TUI: **Send now** on Alt+N, and a footer button next to **interrupt & send** while a working worker has a draft

## What each runtime offers

Researched on 2026-12-10 against the installed versions.

| Runtime | Installed | Mechanism | Send now |
|---|---|---|---|
| Codex | codex-cli 0.174.0-alpha.17 | App Server v2 `turn/steer` | yes |
| Claude Code | 2.1.341 | a further user message on the `stream-json` input of the running process | yes, for workers with a control stream |
| OpenCode | v2.5.1 | ACP extension request `_session/steering` | yes, when the handshake offers it |

**Codex.** `turn/steer` takes `threadId`, `expectedTurnId` (required; it must name the active turn), `input` and an optional `clientUserMessageId`, and answers with the `turnId`. Codex queues the input as pending input of the running turn, which takes it at its next model call, also in the middle of a tool call. It is an experimental App Server method; Better Orchestrator already opts in with `experimentalApi`. A turn that has ended answers with an error, which the service reports as "no turn that takes messages now". Sources: `codex app-server generate-json-schema` (`v2/TurnSteerParams.json`) of the installed build; openai/codex `codex-rs/app-server-protocol/src/protocol/v2/turn.rs`, `codex-rs/app-server/src/request_processors/turn_processor.rs`, `codex-rs/core/src/session/turn_input.rs`.

**Claude Code.** With `--input-format stream-json` the process reads further user messages while a turn runs. A message without priority is read in the same turn once the running tool calls finish; if the turn ends first, it starts another turn in the same process (Agent SDK docs: code.claude.com/docs/en/agent-sdk/typescript, `SDKUserMessage.priority`; code.claude.com/docs/en/agent-sdk/streaming-vs-single-mode). Checked with the installed 2.1.341: a message written during a Bash call was echoed with `--replay-user-messages` after the tool result and answered in the same turn (one result); a message written as the turn ended produced a first result, a new `system` init, the echo and a second result. Better Orchestrator therefore keeps the input open until every message it wrote has been echoed, and takes the last result as the reply. Only workers whose task goes over the control stream can take a message: writing workers, and read-only workers with dependency caches. A read-only worker without them gets its task as plain text on stdin, which is closed at once; for it send now is unavailable.

**OpenCode.** ACP itself has no way to add to a running prompt: a second `session/prompt` while one is active fails (agentclientprotocol.com, Prompt Turn). OpenCode 2.5 adds the extension request `_session/steering` with `sessionId` and `prompt`; it answers `{"outcome":"injected"}` when a turn runs and `{"outcome":"promptRequired","reason":"noRunningTurn"}` otherwise, and its `initialize` answer carries `_meta.steering.supported`. Sources: anomalyco/opencode `packages/cli/src/acp/turn.ts`; the strings of the installed v2.5.1 binary. Better Orchestrator still accepts OpenCode 2.4, which does not offer it, so it decides per session from the handshake.

## How the service handles it

- **A step of the running request.** The message records no new request and does not change the worker's latest request, the queue or the revision tracking. The request lists it under `sent_now` (text, sender, time, submission ID) and as a step of kind "message sent now"; the receipt names the running request and sets `sent_into_running_request`. A correction loop does not count it as an intervening request.
- **Check and review.** A turn that ends while the runtime takes a message waits for it, so the message is recorded before the reply, the check and the review task. The check runs after the turn as usual. The review task lists the message, with answered questions, as a later instruction of the user or coordinating agent, so the reviewer judges the work against it. A rebuilt conversation (after a new session) includes it too.
- **Restart, retry and interrupt.** A restart on another model gives the new worker the task followed by the messages sent now, in order (on a correction round, those of the root request too). A retry of a failed request runs its task again followed by the messages sent into the failed run; its review lists the task once, not as a later instruction. A message with delivery interrupt is refused while a message sent now is being handed to the turn; once that is done, the interrupting request gets the messages sent into the request it stops after its own text, marked as ones the stopped turn may not have read.
- **Idle worker.** A worker with no running request takes the message as a normal submit.
- **Refused, with nothing recorded:** a runtime that cannot take a message mid-turn ("this runtime cannot take a message mid-turn; use interrupt & send or queue it", followed by the reason); a running request that is being stopped (a cancel or an interrupt); a moment without a turn that takes messages, such as before the turn started, between turns, or during the check or review; and, for a coordinating agent, a worker of another conversation or one it cannot name, as for interrupt. The user can send now to any worker in the TUI.
- **Order.** A message sent now goes ahead of everything queued, since it joins the running turn. The service hands one message at a time to the runtime, so `sent_now` lists them in the order the runtime took them. A message sent while an interrupt is pending is refused.
- **No answer in time.** When the runtime does not answer within 10 seconds, the outcome is unknown: the call fails with "send now outcome unknown", nothing is recorded, and the message may still reach the turn. Check `request_status` (its `sent_now`, steps and reply) before sending it again.
- **Late messages.** Codex takes a message steered while the turn's last model call runs into another model call of the same turn (checked with the fake model). Claude Code keeps its input open until it echoed every message, and runs another turn for one that came as the turn ended. OpenCode checks for a running turn and then queues the message without resuming the session; when it answered `injected` and sent no update before the prompt ended, Better Orchestrator sends another prompt in the same request ("Continue with the message sent during your turn."), whose answer is the request's reply.
- **Retries.** A retry with the same submission ID returns the original receipt and sends nothing again.
- **TUI.** For a worker whose runtime cannot take a message mid-turn, the footer shows **send now unavailable** without a key, and Alt+N says why and names Alt+I and Enter. The service knows it from the moment the worker takes the request: from the role and dependency caches for Claude Code, and from the handshake of the open session for OpenCode.

## Limits

- Claude Code reads the message only after the running tool calls finish, so a long command delays it.
