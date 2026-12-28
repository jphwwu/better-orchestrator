# Your first worker

You talk to one AI agent, the [coordinating agent](../GLOSSARY.md#roles), in Claude Code or Codex. It hands tasks to other agents on your Mac, the [workers](../GLOSSARY.md#roles). You watch them in a terminal screen, the TUI (terminal user interface). To see that screen first, with invented workers and without any agent, run `better-orchestrator demo`.

## 1. Install

[Install Better Orchestrator](../README.md#install) and register it with Claude Code or Codex, as described there. The registration uses MCP (Model Context Protocol), the way your agent calls other tools. You don't start anything else: a background service, the shared service, starts by itself on first use.

Run `better-orchestrator doctor` to check the setup. The last line should say "Everything needed is in place." A line with ✗ names a problem and the command that fixes it; lines with · are only notes.

## 2. Start a worker

For several independent changes, [guide a run](coordinating-agent.md#guide-a-run) from a single JSON plan.

Give your coordinating agent the absolute path to a disposable Git repository with an initial commit and a plain-text README.md that has no Quick Start section yet. For example, send this prompt, substituting your repository path for `~/src/acme-api`.

> Use Better Orchestrator to start a Codex writing worker in `~/src/acme-api`. Ask it to add a Quick Start section to README.md, ask me which example command to show, and commit its changes. Configure `grep -Fxq '## Quick Start' README.md` as the writer's check when you start it. Give me the command to watch it.

A writing worker gets a [worktree](../GLOSSARY.md#roles), a separate checkout on its own branch. The agent should return a worker receipt and a command for opening the TUI.

To start the worker from the command line, run the following in the shell where you set `BO_BIN` during installation.

```sh
"$BO_BIN" start --runtime codex --role writing --repo "$HOME/src/acme-api" --name "Quick start" \
  --check "grep -Fxq '## Quick Start' README.md" \
  --task "Add a Quick Start section to README.md. Ask which example command to show, then commit your changes."
```

The receipt includes a `worker_id` for the worker and a `request_id` for this task.

**What a Codex worker can reach.** It changes files only in its worktree, but it can read every file that you can read, also outside the repository. It also gets the MCP servers from your Codex configuration and can use their tools. A repository's own Codex settings apply only if you trusted the repository in Codex. Give it only tasks and repositories you trust. [Known limits](worktree-commands.md)

## 3. Watch

Run the `tui_command` from the receipt in another terminal. Select the worker with ↑/↓ on the left to follow its conversation on the right. Press Ctrl+U or Ctrl+D to scroll and Ctrl+O to expand a step. Press `?` in an empty input for [all keys](images/keys.png). Ctrl+C closes the TUI while work continues. [Cheat sheet](cheat-sheet.md)

When a worker streams thinking, a collapsed **Thinking** line shows the latest line as it arrives. Move to it with Ctrl+P or Ctrl+N, then press Ctrl+O to read the block. When a request finishes, open its summary to see its steps and thinking blocks again. The summary counts tool steps only.

![Working Quick start worker selected on the left with its task and expanded command output on the right](images/watch.png)

## 4. Answer when needed

A [worker question](../GLOSSARY.md#conversations-and-history) asks you for input. The worker shows `◉` and the session tab counts it. Press F3 to jump to the next item that needs you or F4 to open the selected worker's question. Use ↑/↓ to pick an answer, then press Enter. For a free-text question, type the command you use to start your project and press Enter. Esc leaves the question pending. You can configure notifications and sound in F9.

![Worker question asking which command the Quick Start should show, with two options and an Enter to send hint](images/answer.png)

A writing worker started with `--ask-approvals` can also request permission for a blocked operation. Press F4 to read the command, purpose, and requested rights. Scroll to the end of a long review with Ctrl+D. Press `a` to allow once, `d` to deny, or Esc to decide later. [Approvals in the reference](reference.md#use-the-cli-and-the-shared-service)

## 5. Read the result and changes

`◐ ready, unread` signals a reply. Select the worker to see it and click the reply or press F3 to mark it read. The heading and the step summary show how the request finished.

![Completed Docs update worker with an unread reply about the README change and commit](images/result.png)

After the worker finishes, press F10 to see the branch, changes and evidence. Press R to refresh and Esc to go back. Ask your agent to inspect the same evidence with `request_changes`. If you used the CLI, replace `REQUEST_ID` with the ID from the receipt.

```sh
"$BO_BIN" changes REQUEST_ID --patch
```

Better Orchestrator runs the check in the writer's worktree after the task. Look at **Acceptance** in F10 and `acceptance.ready` in `changes`. Even a `completed` request can be blocked.

- **Check passed (revision verified)** means the check passed on the current revision. With no other blockers, F10 shows **Acceptance · ready for manual decision** and `acceptance.ready` is `true`.
- **Check failed** means the command failed, for example because the heading is missing. F10 shows **Acceptance · blocked** and `changes` lists `check failed` in `acceptance.blockers`. Ask the same writer to fix the README and commit the fix. The service runs the check again after that follow-up.
- **Check missing** also blocks acceptance. If the blocker is `check missing`, ask the writer to inspect the final commit in a new request to run the configured check again. If it is `no check configured`, start a new writing worker with the check from step 2 and `--base WORKER_BRANCH` (MCP `base`) set to the original branch. Ask it to inspect the final commit without editing files.

After a new request, refresh F10 on that writer or run `changes` with the new request ID. Follow `acceptance.next_action` for any remaining blockers.

## 6. Review and merge

The check only looks for an exact line, `## Quick Start`, anywhere in README.md. Read the diff and confirm that the heading introduces a real section, the example matches your answer and the command works as described.

For an optional independent review, ask your agent:

> Let a Codex worker review these changes.

Or run the command yourself with the `request_id` of the finished task:

```sh
"$BO_BIN" review REQUEST_ID --reviewer-runtime codex
```

The reviewer only reads; it cannot change your code. It sees the task and the changes, but not the rest of the project. For a review that reads the whole project, your agent can start a [review worker](coordinating-agent.md#choose-how-a-change-is-reviewed) instead. F10 and the writer's conversation show the verdict or findings. Even a clean review leaves a missing or failed check as a blocker. If there are findings, ask your agent to have the writer fix them.

Refresh F10 on the writer that ran the check. If you started a second writer because the first had no check, the first request stays blocked. Read the original diff and confirm that the second writer checked that exact commit. A different commit needs a fresh review of its changes.

Merge only when the checked request is ready for a manual decision, your own checks pass and any review findings are resolved. Ask your agent to merge the verified commit. To merge by hand, run `git merge CHECKED_COMMIT` in your own checkout. Replace `CHECKED_COMMIT` with the full `check.revision.head` from the checked request’s `changes` result.

Later you can use several reviewers at once, have findings [double-checked](reference.md#finding-verification), or let the writer [fix them automatically](reference.md#bounded-correction-rounds).

## 7. Close

Select the worker, press F1, and confirm with Enter. Press Ctrl+Y to find its saved conversation in the archive. A writer that held nothing loses its worktree and branch with the close, and so does a writer whose commits are [provably in `origin/main`](coordinating-agent.md#closing-a-writer-with-commits); merging only in your own checkout is not enough. Otherwise the worktree remains available for reviewed cleanup with F6. By default the service also archives [finished workers](../GLOSSARY.md#roles) after 24 hours. [Archive and preferences](reference.md#open-the-tui)

## If work is stuck

1. Select the worker and read the end of its conversation. `◉` means that it is waiting for you: press F4.
2. Ask your agent what the request is doing, or run `better-orchestrator ps` for a table of all workers.
3. If a request failed or stopped, run `better-orchestrator diagnose REQUEST_ID`. It shows what happened and when. You can then ask your agent to retry the request.

Your history survives a restart of the service. [More about stalled requests](coordinating-agent.md#stalled-requests)
