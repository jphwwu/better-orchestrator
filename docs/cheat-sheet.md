# Cheat sheet

For the first tour see [getting started](getting-started.md). A [worker](../GLOSSARY.md#roles) is a local coding agent; the terminal user interface (TUI) is the screen where you supervise it. Keys apply on the main screen unless a dialog is open. On macOS the key help shows `Ctrl` as `⌃` and `Alt` as `⌥` (Option). The screenshot below shows the older `Alt+` labels.

![The TUI's All keys screen, opened with the question mark key](images/keys.png)

## Keys

| Key | Action |
| --- | --- |
| `F1` | Close worker or selected section after confirmation. |
| `F2` | Cycle worker grouping. |
| `F3` | Find the next item needing you. |
| `F4` | Review the selected worker's pending approval or question; in the Inbox, open the first card, which for a stalled worker is its restart on a new model. |
| `F5` | Find the oldest pending approval. |
| `F6` | Review worktree cleanup. |
| `F7` | Rename worker or change run label. |
| `F8` | Pick a model, restart a failed request, or restart a working one with another model (cancels it). |
| `F9` | Preferences, including notifications and sound. |
| `F10` | Inspect changes and review evidence. |
| `Ctrl+Y` or `F11` | Open or close the archive of closed workers. `F11` shows the desktop on a Mac. |
| `Ctrl+A` | Open or close the Quotas view: what is left of every plan and balance. |
| `F12` | Switch repository scope. |
| `Ctrl+K` | Cancel current and queued work, after asking: Enter cancels, any other key keeps it. |
| `Enter` | Queue your message or start a follow-up on an idle worker. |
| `Ctrl+J` | Insert a line break in a message. |
| `Ctrl+B` (or `Alt+I`) | Interrupt and send. Enter confirms stopping the running request and starting the typed message ahead of queued ones. Esc keeps the draft and the running request. Shown disabled for a worker whose runtime ended its session at an earlier cancel. `Alt+I` needs Option as Meta on a Mac; `Ctrl+B` works in every terminal except inside tmux, whose default prefix it is. |
| `Ctrl+S` (or `Alt+N`) | Send now: put the typed message into the running turn, which goes on. Shown disabled for a runtime that cannot take a message mid-turn. `Alt+N` needs Option as Meta on a Mac; `Ctrl+S` works in every terminal. |
| `Ctrl+R` | Retry a failed request; in the model picker of a working worker, restart its request now (after a confirmation). |
| `Ctrl+E` | Show worker details. |
| `Ctrl+L` | Toggle the Inbox. |
| `Alt+R` (`⌥R` on macOS) | In the Inbox, inspect the selected worker’s question, approval or unread result. If your terminal does not send Option as Meta, click **Inspect selected**. |
| `Ctrl+F` | In the Inbox, list all workers or only the active & unread ones: running, awaiting a decision, or with an unread result. |
| `Ctrl+U` | Scroll up. On the main screen with a typed message and the worker details closed, it deletes all text before the cursor instead (Command+Backspace sends it in most Mac terminals); in the Inbox it always scrolls. |
| `Alt+Backspace` | Delete the word before the cursor (Option+Backspace on a Mac). |
| `Ctrl+D` | Scroll down. |
| `Ctrl+O` | Expand or fold a step, thinking block, or request summary. |
| `Ctrl+P` | Previous step, thinking block, or request summary. |
| `Ctrl+N` | Next step, thinking block, or request summary. |
| `Ctrl+G` | Fold a section or its worker’s refuted findings. |
| `Ctrl+T` | Toggle raw text. |
| `Ctrl+C` | Quit the TUI; workers continue. |
| `Tab` | Next session. |
| `Shift+Tab` | Previous session. |
| `?` | All keys, when the input is empty. |

## Commands

The [command-line interface (CLI)](../GLOSSARY.md#roles) uses the shared service, not a private session. Use `better-orchestrator --help` for arguments and [coordinating-agent.md](coordinating-agent.md) for all operations.

| Command | Purpose |
| --- | --- |
| `tui` | Open the supervision screen. |
| `start` | Start a worker and print its receipt. |
| `wait-worktree` | Get a writer’s verified checkout path and branch. |
| `sessions` | List running sessions. |
| `ps` | Show workers across running sessions and the shared service. |
| `list` | List shared-service workers. |
| `status` | Check a request. |
| `changes` | Inspect changes and evidence. |
| `review` | Request an independent review. |
| `reply` | Print a finished reply without waiting. |
| `wait` | Wait for a reply. |
| `cancel` | Cancel a worker's work. |
| `close` | Archive an idle worker. |
| `serve` | Run the shared service in the foreground. |
| `doctor` | Check the setup and name the fix for each problem; changes nothing. |
| `help` | Show usage. |

## Worker states

A [worker state](../GLOSSARY.md#roles) summarizes what needs your attention:

- `◉` Needs you: a question or approval is pending (`awaiting approval`).
- `●` Working: a request is queued, active, canceling or closing. A request whose runtime has been silent past its stall limit reads `stalled` here and in `ps`; `ps` adds `· silent 2 min` once the silence is shown.
- `✕` Failed: the latest request failed.
- `◐` Ready, unread: a reply is waiting to be read.
- `○` Ready, read: no unread reply or higher-priority state.
