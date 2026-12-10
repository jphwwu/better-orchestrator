# Your first worker

Try the TUI without any agent: `better-orchestrator demo`.

## 1. Install and start the service

[Install Better Orchestrator](../README.md#install), and register the MCP server with Claude Code or Codex. The shared service starts by itself on first use. This tour uses it so your agent and the CLI can see the same worker.

## 2. Start a worker

Give your [coordinating agent](../GLOSSARY.md#roles) the absolute path to a disposable Git repository with an initial commit and a README. For example, send this prompt, substituting your repository path for `~/src/acme-api`.

> Use Better Orchestrator to start a Codex writing worker in `~/src/acme-api`. Ask it to add a Quick Start section to README.md, ask me which example command to show, and commit its changes. Give me the command to watch it.

A writing worker gets a [worktree](../GLOSSARY.md#roles), a separate checkout on its own branch. The agent should return a worker receipt and a command for opening the TUI.

To start the worker from the command line, run the following in the shell where you set `BO_BIN` during installation.

```sh
"$BO_BIN" start --runtime codex --role writing --repo "$HOME/src/acme-api" --name "Quick start" \
  --task "Add a Quick Start section to README.md. Ask which example command to show, then commit your changes."
```

The receipt includes a `worker_id` for the worker and a `request_id` for this task.

## 3. Watch

Run the `tui_command` from the receipt in another terminal. Select the worker with ↑/↓ on the left to follow its conversation on the right. Press Ctrl+U or Ctrl+D to scroll and Ctrl+O to expand a step. Press `?` in an empty input for [all keys](images/keys.png). Ctrl+C closes the TUI while work continues. [Cheat sheet](cheat-sheet.md)

When a worker streams thinking, a collapsed **Thinking** line shows the latest line as it arrives. Move to it with Ctrl+P or Ctrl+N, then press Ctrl+O to read the block. When a request finishes, open its summary to see its steps and thinking blocks again. The summary counts tool steps only.

![Working Quick start worker selected on the left with its task and expanded command output on the right](images/watch.png)

## 4. Answer when needed

A [worker question](../GLOSSARY.md#conversations-and-history) asks you for input. The worker shows `◉` and the session tab counts it. Press F3 to jump to the next item that needs you or F4 to open the selected worker's question. Use ↑/↓ to pick an answer, then press Enter. Esc leaves the question pending. You can configure notifications and sound in F9.

![Worker question asking which command the Quick Start should show, with two options and an Enter to send hint](images/answer.png)

A writing worker started with `--ask-approvals` can also request permission for a blocked operation. Press F4 to read the command, purpose, and requested rights. Scroll to the end of a long review with Ctrl+D. Press `a` to allow once, `d` to deny, or Esc to decide later. [Approvals in the reference](reference.md#use-the-cli-and-the-shared-service)

## 5. Read the result and changes

`◐ ready, unread` signals a reply. Select the worker to see it and click the reply or press F3 to mark it read. The heading and the step summary show how the request finished.

![Completed Docs update worker with an unread reply about the README change and commit](images/result.png)

Press F10 to see the branch, file changes, and recorded tests and review evidence. Press R to refresh and Esc to go back. If the view says `Latest test · unavailable`, check the change yourself. A coordinating agent can inspect the same evidence with `request_changes` or `better-orchestrator changes REQUEST_ID --patch` on the shared service.

## 6. Review and merge

### Independent review

Separate read-only workers review a snapshot of the writer's changes against the original task. Ask the coordinator to request a review, or choose one of these shared-service commands and substitute the finished writer request ID.

```sh
"$BO_BIN" review REQUEST_ID --reviewer-runtime codex
"$BO_BIN" review REQUEST_ID --reviewer codex,effort=high,focus=tests --reviewer claude-code,focus=correctness
```

For a panel, repeat `--reviewer RUNTIME[,model=NAME][,effort=LEVEL][,focus=FOCUS]` for up to three reviewers. A focus tells a reviewer where to look first. Choose `general` (the default), `correctness`, `tests`, or `security`.

Find the verdict and findings in the writer's TUI conversation, in F10, or under `review` in `status REQUEST_ID`. A clean verdict requires a complete capture and a clean result from every reviewer. Check the test results separately, even when the review is clean.

### Finding verification

Add `--verify-findings` to let a separate read-only verifier try to refute each finding against the same snapshot before corrections. Optionally select its runtime and effort with a flag such as `--verifier codex,effort=high`. Successful verification forwards only confirmed findings for correction.

### Correction rounds

The first review is round zero. In each correction round, the original writer addresses findings from the previous review, then a fresh review checks the updated changes. Use `--correction-rounds N` on `start`, `submit`, or `review`, or set `reviewer.correction_rounds` in MCP. Save the reviewer and limit in a worker profile to reuse them with `start --profile implementer-reviewed`. For later requests, choose the profile again with `submit --profile` or `review --profile`. [Worker profile examples](worker-profiles.md#cli)

```sh
"$BO_BIN" start --runtime codex --role writing --repo "$HOME/src/acme-api" \
  --task "Add a Quick Start section to README.md and commit your changes." \
  --reviewer-runtime codex --reviewer-effort high --correction-rounds 3
```

The positive integer sets a maximum. The service has no fixed upper cap, so `--correction-rounds 100` allows up to 100 rounds and stops sooner when a review is clean or another stop reason applies. Every round costs tokens.

Follow `correction.rounds` and `correction.stop_reason` in `status REQUEST_ID`, or use the writer's TUI conversation and F10. The loop can stop for any of these reasons.

- `clean`, `no confirmed findings`, `round limit reached`, or `unchanged code`.
- `incomplete review`, `stale or unverified review`, `intervening request`, `ownership changed`, `writer unavailable`, or `worker not found`.
- `failed`, `canceled`, `interrupted` (including a service restart), or an error starting with `review failed:`, `correction failed:`, or `could not record verdict:`.

To stop future rounds, select and cancel the original writer in the TUI or run `"$BO_BIN" cancel WRITER_WORKER_ID`. Cancel each active reviewer separately to stop its current review. [Review and correction details](reference.md#bounded-correction-rounds)

After checking the changes, tests, and review, ask the coordinator to merge. To merge by hand, run `git merge WORKER_BRANCH` in your target checkout using the branch name shown in F10.

## 7. Close

Select the worker, press F1, and confirm with Enter. Press Ctrl+Y to find its saved conversation in the archive. A writer that held nothing loses its worktree and branch with the close; otherwise the worktree remains available for reviewed cleanup with F6. By default the service also archives [finished workers](../GLOSSARY.md#roles) after 24 hours. [Archive and preferences](reference.md#open-the-tui)

## If work is stuck

Read the conversation and ask the coordinator for request status. On the shared service, `better-orchestrator list` shows worker records. `better-orchestrator ps` shows a table of workers from the shared service and running private sessions.

The shared service log defaults to `~/.better-orchestrator/service.log`. History survives a service restart. An interrupted request may need to be retried. [Shared service reference](reference.md#use-the-cli-and-the-shared-service)

To analyse a request that stalled, was canceled or failed, run `better-orchestrator diagnose REQUEST_ID`. It prints the request's timeline, the lines the service logged for it and where the runtime's own record is: for OpenCode a sanitized session export under `~/.better-orchestrator/runtime-records` (kept 7 days, 1 GB in all), for Claude Code its transcript. A private session writes its log to `sessions/ID/service.log` in the state directory, and the MCP tool `diagnose_request` works there; the command works against the shared service. [Details for coordinating agents](coordinating-agent.md#stalled-requests)
