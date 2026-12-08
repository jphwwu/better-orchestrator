# Your first worker

## 1. See the idea

Better Orchestrator lets a [coordinating agent](../GLOSSARY.md#roles) delegate work to a [worker](../GLOSSARY.md#roles), a separate local coding agent, while you watch and intervene. Its [terminal user interface (TUI)](../GLOSSARY.md#roles) is a text screen in your terminal; the coordinator gets the worker's reply. This is the TUI with one finished worker, shortened:

```text
 ◆ Better Orchestrator   shared •1   F12 repo only   ⌃L inbox        ⌃Y archive
╭─ Workers · by conversation ·…─╮╭─ first-worker · writing · luna low · ▓░░░░░ 3% ─╮
│ ▾ tour              • 1 reply ││ ◐ ready, unread · Reply received               │
│ ▌ ◐ first-worker ready •      ││ Coordinating agent · completed                 │
│ ▌ ⎇ +0 ~1 · Codex · luna · 3% ││ │ Create README.md additions: append a one-…   │
│                               ││   ▸ 5 steps · 21s                             │
│                               ││ Worker reply · unread                          │
│                               ││ │ Appended “Hello from the worker” to README…  │
│                               │├────────────────────────────────────────────────┤
│                               ││ ›  Message this worker · Enter to send         │
╰─⌃G fold F2 group             ─╯╰────────────────────────────────────────────────╯
 F3 attention   F10 changes   ⌃E details   F7 rename                  ? all keys
```

The worker list is on the left, the selected worker's conversation on the right, and the keys that matter are in the last line. [How it works](how-it-works.md) explains the parts.

## 2. Build

From the Better Orchestrator checkout, with Go 1.25 or newer installed:

```sh
mkdir -p bin
go build -o bin/better-orchestrator ./cmd/better-orchestrator
```

Success is a `bin/better-orchestrator` executable and no output. Keep this terminal in the checkout for the next command.

## 3. Connect your agent

The [Model Context Protocol (MCP)](../GLOSSARY.md#integrations) lets an agent call local tools. Register the executable with Claude Code, using the absolute path produced by `$PWD`:

```sh
claude mcp add better-orchestrator -- "$PWD/bin/better-orchestrator" mcp
```

Claude Code reports that the server was added (its wording depends on its version); open a new Claude Code conversation to use it. For Codex, register the same executable with `codex mcp add better-orchestrator -- "$PWD/bin/better-orchestrator" mcp`. Each conversation gets a private [session](../GLOSSARY.md#roles), its own service and workers; see the [README](../README.md#give-each-conversation-its-own-workers) for resuming it.

To check the executable before registering it, run `bin/better-orchestrator --help`. It lists the `mcp` command:

```text
  mcp [--session ID] [--name LABEL]
                               Run an MCP server over stdio that owns a private session
```

## 4. Start a first worker

Create a disposable Git repository with an initial commit, then give Claude Code its absolute path. For example, ask: “Use Better Orchestrator to start a writing worker in `/absolute/path/to/throwaway-repo`. Ask it to add a greeting to a new README and commit its work. Tell me the command to watch it.” Replace the path with your repository's path.

A writing worker gets a [worktree](../GLOSSARY.md#roles), a separate checkout on its own branch. You should receive a worker receipt and a command for opening its session in the TUI. Keep the conversation open while it works.

To start the same worker yourself, use the command line. It uses the [shared service](../README.md#use-the-cli-and-the-shared-service), which starts in the background on first use:

```sh
bin/better-orchestrator start --role writing --repo /absolute/path/to/throwaway-repo --name first-worker \
  --task "Append a one-line greeting to README.md and commit your work."
```

The receipt, shortened:

```json
{"worker_id":"worker_MEDCHOYD…","request_id":"request_KKV3SJ4U…","runtime":"codex","tui_command":"…/better-orchestrator tui --repo …/throwaway-repo"}
```

Use `worker_id` to address the worker and `request_id` to ask about this request.

## 5. Watch

Run the TUI command from the receipt in another terminal. The worker list appears on the left; select the worker with ↑/↓ to see its conversation on the right. Press Ctrl+U/Ctrl+D to scroll, Ctrl+O to expand a step, and `?` in an empty input for all keys. Ctrl+C closes the screen while workers continue. A [worker state](../GLOSSARY.md#roles) is the displayed status: `●` means working, `◐` means a reply is unread and `○` means it was read. You should see the task, its steps and, when it is done, the reply with `◐ ready, unread` at the top, as in step 1. The [cheat sheet](cheat-sheet.md) lists the rest.

## 6. Answer when needed

A [worker question](../GLOSSARY.md#conversations-and-history) asks you for input; an [approval](../GLOSSARY.md#conversations-and-history) asks permission for one displayed operation. Workers do not ask for approvals by default: a blocked step is declined and reported ([decision 0011](adr/0011-workers-do-not-ask-by-default.md)). To see one, start a writing worker with `--ask-approvals` and a task the sandbox blocks, such as `curl -sI https://example.com`.

While it waits, the worker shows `◉ awaiting approval`, the header counts it (`◉1`) and a macOS notification can announce it; configure notifications and sound in F9. Press F3 to jump to the oldest item that needs you; for an approval, F3 or F4 opens its review:

```text
╭─ Review approval ─────────────────────────────────────────────────╮
│ Worker worker_673POKKI…                                           │
│ Operation command                                                 │
│ Purpose "May I run the requested curl command outside the sandbox │
│ to reach example.com?"                                            │
│ Rights "Run this command once with elevated permissions"          │
│ Command "/bin/zsh -lc 'curl -sI https://example.com'"             │
╰───────────────────────────────────────────────────────────────────╯
 a Allow once   d Deny   ⌃K cancel worker   F3 attention   Esc back
```

Read it, then press `a` to allow once, `d` to deny, or Esc to decide later. Allow stays unavailable until you have scrolled a long review (Ctrl+D) to its end. A worker question appears the same way; pick an answer and press Enter. When you have decided, the item disappears and the worker continues. If you do not want the operation at all, press Ctrl+K to cancel the worker.

## 7. Read the result and changes

Select the worker and read its reply. Press F10 for the worker's changes, tests and review evidence; R refreshes it, Esc goes back. You should see the branch, the changed files and the diff:

```text
╭─ Worktree changes · first-worker ──────────────────────────────────╮
│ R refresh changes, evidence and GitHub                             │
│ Branch better-orchestrator/worker_MEDCHOYD…                        │
│ Base commit 873cd39d…                                              │
│ Latest test · unavailable                                          │
│ Committed                                                          │
│   "README.md"                                                      │
│ Committed diff                                                     │
│ +Hello from the worker                                             │
╰────────────────────────────────────────────────────────────────────╯
```

"Latest test · unavailable" means no test run was recorded; check it before you trust a result. A coordinator reads the same facts with `request_changes`. From a shell, use `better-orchestrator changes REQUEST_ID --patch` for a worker on the shared service; its output lists `committed`, `staged` and `unstaged` files, each with a `patch`. A private session's worker is not accessible through the CLI.

## 8. Review

Ask the coordinator to request an independent review of the finished writing request, or run it yourself on the shared service:

```sh
bin/better-orchestrator review REQUEST_ID --reviewer-runtime codex
```

An [independent review](../GLOSSARY.md#conversations-and-history) uses separate read-only workers; a [review panel](../GLOSSARY.md#conversations-and-history) can contain up to three reviewers. The receipt names the reviewer's `worker_id` and `request_id`. About ten seconds later the conversation and F10 show the panel; the reviewer closes itself:

```text
Independent review · clean
Reviewed revision f3fdb4e2…
Reviewer 1 · codex · gpt-6-luna · general · clean
```

An optional [finding verification](../GLOSSARY.md#conversations-and-history) checks findings before corrections. You should see a verdict and any findings; a clean verdict alone does not prove tests passed (F10 still said "Latest test · unavailable").

## 9. Merge

Ask the coordinator to check the review and tests, then merge the worker branch into the target branch. The worker never pushes; the coordinator and you retain responsibility for merging and pushing. To merge by hand, run in your repository, with the branch name from F10:

```sh
git merge better-orchestrator/worker_MEDCHOYD…
```

You should see the change in the target checkout (here a fast-forward: `README.md | 2 ++`).

## 10. Close

Select the worker, press F1 and confirm with Enter. The TUI asks "Close first-worker?" and then shows "Worker closed · History saved". The worker leaves the live list and its conversation is available with Ctrl+Y (F11 on a keyboard where it is free), where it appears as `first-worker · shared`. The worktree remains for reviewed cleanup with F6. A [finished worker](../GLOSSARY.md#roles) is archived automatically after 24 hours by default; F9 changes that wait. It must meet the clean and merged conditions described in the [README](../README.md#open-the-tui).

## 11. If work is stuck

Check the conversation and ask the coordinator for request status. For the shared service, `better-orchestrator list` lists its workers as JSON and `better-orchestrator ps` prints a table that also includes running private sessions; CLI `list` cannot inspect private workers:

```text
ID        NAME          RUNTIME  MODEL       REPOSITORY  STATE            TIME  NEEDS
MEDCHOYD  first-worker  Codex    gpt-6-luna  repo        ◐ ready, unread  —     —
```

With no worker running, `list` prints `{"workers":[]}` and `ps` prints `No workers are running.`

The shared service log is `~/.better-orchestrator/service.log` (or `service.log` in the directory named by `BETTER_ORCHESTRATOR_STATE_DIR`); it stays empty while nothing goes wrong. When every shared worker is idle, stop the foreground `serve` process with Ctrl+C, or stop the background service process, whose ID is in `service.pid` in the same directory (`kill "$(cat ~/.better-orchestrator/service.pid)"`). The next CLI call starts the service again; run `better-orchestrator serve` to start it in the foreground. Private sessions are restarted by their MCP client. You should see your workers and history again (closed workers in the archive); an interrupted request may need a retry. See the [full reference](../README.md#use-the-cli-and-the-shared-service).
