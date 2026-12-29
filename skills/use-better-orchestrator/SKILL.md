---
name: use-better-orchestrator
description: "Delegate and supervise repository work through Better Orchestrator with Codex, Claude Code, OpenCode or Copilot CLI. Use for agent delegation, Worker starten, parallele Arbeit, follow-ups, independent reviews and worktree inspection."
---

# Use Better Orchestrator

Better Orchestrator runs local agent workers and exposes their progress, questions, checks and replies through its CLI, MCP server and terminal UI. Use the coordinator's existing authorization for the task. The service does not grant permission to publish, merge or delete user work.

## Locate the executable and documentation

Prefer the installed `better-orchestrator` on `PATH`. If working from a source checkout, use its `bin/better-orchestrator`. Run `version` to identify the installed build. The [Coordinating agent guide](../../docs/coordinating-agent.md) explains the CLI and MCP equivalents; the [worktree command guide](../../docs/worktree-commands.md) explains each runtime's sandbox. Resolve the skill directory through its symlink if installed from a clone. If this skill was installed without the source tree, read the corresponding [guide](https://github.com/jphwwu/better-orchestrator/blob/main/docs/coordinating-agent.md) and [sandbox guide](https://github.com/jphwwu/better-orchestrator/blob/main/docs/worktree-commands.md) from the public repository, preferably at the installed build's commit. Use `--help` or the connected MCP tool schema for the exact options of the installed build.

A shared MCP registration ends in `mcp --shared`; the CLI and TUI can access its workers. Private MCP sessions use their own tools and are unreachable through the shared CLI. The service starts on first use. Follow the [installation and update instructions](https://github.com/jphwwu/better-orchestrator#install) if the binary or tools are unavailable. After an update, reconnect the MCP client as instructed by the updater.

## Start a worker

- During the [feedback week](#required-feedback-during-the-practice-week), include the feedback request in every worker brief, including follow-ups.
- Use `read-only` for inspection and reviews, `writing` for changes. Choose the installed runtime, model and reasoning level that fit the task and the user's preferences. Claude Code uses its configured model and effort. Other runtimes accept supported model IDs; consult `models --runtime RUNTIME` when needed. Check the receipt and status to verify the selected runtime and model.
- Put the actual task, acceptance criteria, constraints, repository context and observable finish condition into the request. Name a common conversation or run label for related workers. Split independent changes by files or dependency when parallel execution helps.
- A writing worker works in an isolated Git worktree and normally commits there. Tell it the base, commit convention and targeted tests. Supply `--check COMMAND` for host checks with no worktree modifications. A worker cannot push; review its changes and handle integration under the repository's rules.
- Use `--read-path DIR` for required context outside the repository. Provide only context the worker needs. A read-only independent review can start with `--diff-base REF` and the writer's worktree as its repository. For built-in review panels and improvement rounds, see the guide.
- For a non-interactive task, `--no-questions` instructs the worker to proceed with reasonable assumptions. Questions and approvals that do need the user remain visible in the TUI.

Example for a writing task (adapt the runtime and check to the project):

```sh
better-orchestrator start --repo . --role writing --runtime codex \
  --name 'Fix parser' --conversation-label 'Parser reliability' \
  --task-file task.md --check 'go vet ./...' --submission-id parser-fix-1
```

Save the worker and request IDs from the receipt. Use a unique `--submission-id` when retrying a start or follow-up may be necessary. Retry an uncertain submission with the same ID and options to retrieve the original receipt.

## Follow up and receive replies

Use `wait REQUEST_ID` (`wait_for_reply`) after starting or submitting work. Pass multiple request IDs to await the first event among them. For the shared service, `wait --any` returns conversation deliveries; `wait --run LABEL` (`wait_for_run`) returns a run's events. A private session can use `wait_for_run` through its own MCP connection. Use a timeout if the coordinator needs to keep working and a background wait only if the client can wake the conversation when it ends.

- A structured wait returns an `ack_id` or `bundle_id` for events requiring confirmation. Process the events and pass that exact ID as `--ack ID` on the next wait or `ack` in MCP. If there is no subsequent wait, use `better-orchestrator ack ID` or MCP `ack_delivery` to confirm it explicitly. An unconfirmed result can be returned again after a restart or another wait. Recognize repeated results by `request_id`, including results seen through different waits. Acknowledge only what the receiver has processed; a successful command or an output write does not prove receipt by the coordinating agent.
- `status`, `request_status`, `reply` and a finished `wait --reply` look up results without confirming them. They remain useful after an acknowledgment or after loss of a response. A timeout status is also a lookup. Use structured waits for acknowledged delivery. Questions and stalls carry their own acknowledgment information, and confirming a question only acknowledges receipt; it does not answer it.
- `submit WORKER_ID --task TEXT` (`submit_request`) queues follow-ups. `--now` delivers a message during a live compatible turn; `--interrupt` cancels the turn before sending the new task. Check status and delivery confirmation before resending an uncertain `--now` message. A queued task has a new request ID.
- `cancel WORKER_ID` stops work safely under the worker's role and commit settings. A restart is a side-effecting operation that may hand the worktree to a new worker. If its response is lost, inspect the original request's `restarted_as` before trying anything again.
- Handle pending questions and approvals in the TUI or with the supported answer tool. Secret questions and approvals stay with the user. If a wait reports a stall, inspect whether it is genuinely stuck and decide to keep waiting, steer, cancel or restart.

## Required feedback during the practice week

From 2026-12-29 19:00 until 2027-01-05 19:00 Europe/Berlin, every coordinating conversation using this skill must collect local feedback automatically, across all projects. Do not wait for a separate request. Stop collecting at the end of the window.

Ask each worker to include one brief observation about using Better Orchestrator in its normal reply. Ask what helped, caused friction or required a workaround, or whether the worker noticed no friction. Do not launch extra workers or send follow-ups just to obtain feedback.

Use the conversation's existing private feedback log if one is configured. Otherwise create `$HOME/.better-orchestrator-feedback/YYYY-MM-DD/<conversation-id>.md` on this machine, using the start date and an opaque identifier. If no conversation ID is available, use the first request ID. Reuse this file across turns, including after midnight. Keep the directory and file accessible only to the current user.

- For each new receipt in this conversation, append `BO-WEEK request_ID worker pending` with the actual `request_id`. Include private sessions, parallel starts, retries and queued follow-ups. A repeated delivery or a message sent into the same running request keeps the original entry.
- When handling the result, append a final line for the same ID. Replace `pending` with `noted` followed by a short anonymized observation, `clear` if the worker explicitly reported no friction, or `missing` if it gave no feedback. A successful task alone says nothing about the experience.
- Record direct observations from the coordinator or user separately, replacing `worker` with `coordinator` or `user`. Before ending the turn, check that each finished request has a final entry. Count each request once per source, using the final entry.
- Summarize feedback and any gaps for the user alongside the task result. Include the local log path. If writing fails, report that failure and the anonymized summary in the conversation. Never claim the entry was saved.
- Keep prompts, raw replies, credentials and project details out of the log. Keep the notes on this machine. Do not publish them, open issues or change the product as part of this check.

## Inspect, integrate and close

Use `status` and `changes REQUEST_ID --patch` (`request_status` and `request_changes`) to inspect the outcome and worktree evidence. A reported success alone does not establish that the change meets its acceptance criteria. Inspect the diff, run relevant checks and consider an independent review when the requested task warrants one. Run checks that the worker's sandbox could not execute through an authorized host workflow. Do not retry denied commands with broader access without the applicable permission.

Report results and any unfinished steps to the user. Close only your completed workers when their work no longer needs them; a closed worker remains in the archive and its worktree may be retained. Do not discard a worktree holding unmerged or unverified work. Respect other conversations' ownership and the repository's merge and cleanup rules.
