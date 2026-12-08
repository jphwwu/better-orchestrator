# Your first worker

## 1. Install and start the service

[Install Better Orchestrator](../README.md#install), register the MCP server with Claude Code or Codex, and start the shared service. This tour uses the shared service so your agent and the CLI can see the same worker.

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

Run the `tui_command` from the receipt in another terminal. Select the worker with ↑/↓ on the left to follow its conversation on the right. Press Ctrl+U or Ctrl+D to scroll and Ctrl+O to expand a step. Press `?` in an empty input for all keys. Ctrl+C closes the TUI while work continues. [Cheat sheet](cheat-sheet.md)

![Working Quick start worker selected on the left with its task and expanded command output on the right](images/watch.svg)

## 4. Answer when needed

A [worker question](../GLOSSARY.md#conversations-and-history) asks you for input. The worker shows `◉` and the session tab counts it. Press F3 to jump to the next item that needs you or F4 to open the selected worker's question. Use ↑/↓ to pick an answer, then press Enter. Esc leaves the question pending. You can configure notifications and sound in F9.

![Worker question asking which command the Quick Start should show, with two options and an Enter to send hint](images/answer.svg)

A writing worker started with `--ask-approvals` can also request permission for a blocked operation. Press F4 to read the command, purpose, and requested rights. Scroll to the end of a long review with Ctrl+D. Press `a` to allow once, `d` to deny, or Esc to decide later. [Approvals in the reference](reference.md#use-the-cli-and-the-shared-service)

## 5. Read the result and changes

`◐ ready, unread` signals a reply. Select the worker to see it and click the reply or press F3 to mark it read. The heading and the step summary show how the request finished.

![Completed Quick start worker with an unread reply about the README change and commit](images/result.svg)

Press F10 to see the branch, file changes, and recorded tests and review evidence. Press R to refresh and Esc to go back. If the view says `Latest test · unavailable`, check the change yourself. A coordinating agent can inspect the same evidence with `request_changes` or `better-orchestrator changes REQUEST_ID --patch` on the shared service.

## 6. Review and merge

Ask the coordinator to request an [independent review](../GLOSSARY.md#conversations-and-history), or run `better-orchestrator review REQUEST_ID --reviewer-runtime codex` on the shared service. The receipt gives you the reviewer's request ID. When it finishes, look for its verdict and findings in the conversation or F10.

After checking the changes, tests, and review, ask the coordinator to merge. To merge by hand, run `git merge WORKER_BRANCH` in your target checkout using the branch name shown in F10.

## 7. Close

Select the worker, press F1, and confirm with Enter. Press Ctrl+Y to find its saved conversation in the archive. The worktree remains available for reviewed cleanup with F6. By default the service also archives [finished workers](../GLOSSARY.md#roles) after 24 hours. [Archive and preferences](reference.md#open-the-tui)

## If work is stuck

Read the conversation and ask the coordinator for request status. On the shared service, `better-orchestrator list` shows worker records. `better-orchestrator ps` shows a table of workers from the shared service and running private sessions.

The shared service log defaults to `~/.better-orchestrator/service.log`. History survives a service restart. An interrupted request may need to be retried. [Shared service reference](reference.md#use-the-cli-and-the-shared-service)
