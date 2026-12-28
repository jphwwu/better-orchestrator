# Better Orchestrator

Your chat agent hands coding tasks to Codex, Claude Code, OpenCode, and Copilot CLI workers while you watch them work, answer questions, and review approvals in one terminal UI.

![Better Orchestrator showing workers on the left and a running task with command output on the right](docs/images/watch.png)

## Why Better Orchestrator

- Follow live progress and command output, then read the result in the same conversation. Your coordinating agent can collect the reply too.
- Run multiple workers locally. Each writing worker gets its own Git worktree and branch.
- Workers run in a sandbox without approval prompts by default. You can opt in to approvals for a writing worker and decide them in the TUI. Workers never push. Your coordinating agent handles the merge.

## Requirements

| Component | Requirement |
| --- | --- |
| Build and install | Go 1.25 or newer. Git for source checkouts and worker worktrees. |
| Codex workers | macOS or Linux with a signed-in Codex CLI that supports App Server. |
| Claude Code workers | macOS with a signed-in Claude Code CLI. |
| OpenCode workers | macOS with the OpenCode CLI configured and signed in to your provider. |
| Copilot CLI workers | macOS with Copilot CLI installed and signed in through `copilot login`. Measured with 1.0.125. |

To run all workers on GitHub Copilot, follow [Set up a Mac for workers on GitHub Copilot](docs/copilot-setup.md). Choose `--runtime copilot` for Copilot CLI workers. Their commands have no network or localhost access, so tests against a local database cannot run there. A different CLI installation or version may be refused at start, with its path in the error. See [Copilot CLI workers](docs/worktree-commands.md#copilot-cli-workers).

Set up the runtimes you plan to use.

## Install

### Install with Go

```sh
GOPROXY=direct go install github.com/jphwwu/better-orchestrator/cmd/better-orchestrator@main
```

Add Go's binary directory to your `PATH` (`GOBIN` if set, otherwise the `bin` directory under the first entry in `GOPATH`, usually `~/go/bin`). Save the absolute path for the commands below.

```sh
BO_BIN="$(command -v better-orchestrator)"
```

### Build from a clone

```sh
git clone https://github.com/jphwwu/better-orchestrator.git
cd better-orchestrator
mkdir -p bin
go build -o bin/better-orchestrator ./cmd/better-orchestrator
BO_BIN="$PWD/bin/better-orchestrator"
```

### Register the MCP server

Run the command for your coordinating agent in the shell where you set `BO_BIN`. These registrations use the shared service, so you can also inspect the same workers from the CLI.

```sh
# Claude Code
claude mcp add --scope user better-orchestrator -- "$BO_BIN" mcp --shared

# Codex
codex mcp add better-orchestrator -- "$BO_BIN" mcp --shared
```

Then check the setup with `better-orchestrator doctor`. To refresh an existing registration, use **/mcp → Reconnect** in Claude Code or restart the session in other clients ([per client](docs/coordinating-agent.md#your-client)). `doctor` prints one line per check (the binary, the shared service, the MCP registrations of Claude Code and Codex, the installed runtimes) and, for a problem, the command that fixes it. It only reads; it changes nothing. See the [reference](docs/reference.md#check-the-setup-with-doctor).

Open a conversation in your coordinating agent and give it the first task there. Workers appear in the TUI as the agent starts them.

For a private service per conversation, register with `mcp` alone. Only its owning conversation can address those workers. The TUI can supervise them, and they stop when the conversation disconnects. An intentional private registration can stay in place when `doctor` recommends the shared setup. See the [private session setup](docs/reference.md#give-each-conversation-its-own-workers).

### Agent skill

The repository includes a self-contained [use-better-orchestrator skill](skills/use-better-orchestrator/SKILL.md) for coordinating agents. Install the skill directory through your client's skill installation mechanism, or link it from a source clone. For Codex, run this from the clone's root:

```sh
mkdir -p "$HOME/.agents/skills"
ln -s "$PWD/skills/use-better-orchestrator" "$HOME/.agents/skills/use-better-orchestrator"
```

Claude Code uses `$HOME/.claude/skills` in both commands. If the skill name already exists, inspect its current location before changing the link. A pull of the clone updates the linked skill and its documentation. The skill also works with a Go-installed binary and links to the public guides.

### Open the TUI

There is nothing to start by hand. The shared service starts in the background the first time your agent uses Better Orchestrator through the MCP registration, and so does any CLI command that needs it. To watch your workers, run this in any terminal:

```sh
better-orchestrator
```

If you built from a clone, use the absolute path to `bin/better-orchestrator`. Run `better-orchestrator demo` to explore the TUI offline with fictional workers. To run the service in the foreground and see its log, use `"$BO_BIN" serve` instead.

### Update

For a Go installation, check your build and update to the latest commit on main.

```sh
better-orchestrator version
better-orchestrator update
```

Use `version --json` for JSON output. The updater runs `GOPROXY=direct go install github.com/jphwwu/better-orchestrator/cmd/better-orchestrator@main`, verifies the candidate, replaces the executable at its current path and restarts the shared service when its build changes. If the new service fails to start, the run that installed it (not a repeat) restores the previous executable and service. If any shared worker is busy, the updater lists the workers and exits with status 2. Run `better-orchestrator update --wait` to wait up to two hours. If the install fails offline, the existing service keeps running.

If you build from a clone on main, run `git pull --ff-only` and `scripts/update-service.sh` from the main checkout. It signs the build with your Apple Development identity when you have one (else ad-hoc), so the Keychain keeps handing the quota keys to the service after an update.

After updating, use **/mcp → Reconnect** in each running Claude Code session to load the new MCP tools. Restart sessions in clients without a reconnect option. Let any private session's workers finish before reconnecting it, since its workers run inside the MCP process. MCP registrations stay valid at the same executable path. If the binary moved, remove the registration and add it again with the new path.

### Uninstall

Close the MCP clients and [stop the shared service](#stop-the-shared-service). Remove the MCP registrations you added.

```sh
claude mcp remove --scope user better-orchestrator
codex mcp remove better-orchestrator
```

Remove the installed binary with `rm "$BO_BIN"` after setting `BO_BIN` to its absolute path as above. Save any worktrees, settings, and conversation history you want to keep. To delete the remaining local state, run `rm -r ~/.better-orchestrator`, or remove your custom state directory if you set `BETTER_ORCHESTRATOR_STATE_DIR`.

### Stop the shared service

Press Ctrl+C in the terminal running `serve`. If it started in the background, read the PID from `~/.better-orchestrator/service.pid` (or from `service.pid` in your custom state directory). Use `ps -p PID -o command=` to confirm that the PID belongs to your Better Orchestrator service before running `kill PID`.

### Save a review profile

A profile saves the settings you repeat. This one starts a writing Codex worker and reviews each request with a panel of two OpenCode models. Replace the model names with ones your OpenCode configuration offers:

```sh
better-orchestrator profile save panel-review --runtime codex --role writing \
  --reviewer opencode,model=PROVIDER/MODEL_A,focus=correctness \
  --reviewer opencode,model=PROVIDER/MODEL_B,focus=tests
```

A coordinating agent saves the same profile with `save_worker_profile`:

```json
{
  "name": "panel-review",
  "runtime": "codex",
  "role": "writing",
  "reviewer": {
    "reviewers": [
      {"runtime": "opencode", "model": "PROVIDER/MODEL_A", "focus": "correctness"},
      {"runtime": "opencode", "model": "PROVIDER/MODEL_B", "focus": "tests"}
    ]
  }
}
```

Use it with `start --profile panel-review`, and preview it with `start --preview --profile panel-review`. See [worker profiles](docs/worker-profiles.md).

## Workers, conversations and the archive

**Shared or private.** The registrations above end in `mcp --shared`, so every conversation that uses them talks to one shared service. Each worker remembers the conversation that started it. In a recognized conversation, `list_workers` and `better-orchestrator list` default to its workers. Use `all: true` or `list --all` to see every worker in the shared service. For a private session, register the executable with `mcp` alone, for example `claude mcp add --scope user better-orchestrator -- "$BO_BIN" mcp`. Only the owning conversation can address those workers through MCP. The CLI can show them in `ps`, and its worker commands reach only the shared service. `session_info` tells which one a conversation has.

**Grouping.** The TUI shows the workers of all conversations. Press **F2** to group them by conversation, run or state, or to show a flat list.

**Closing.** **F1** closes the selected worker, including a failed one. **Ctrl+X** (`⌃X` on a Mac) closes all failed workers and **Alt+X** (`⌥X`; the terminal must send Option as Meta) all finished workers of the selected section, or of the whole tab when the list is flat, after a confirmation that names the count. A worker that got new work after you opened the confirmation stays open.

**Interrupt and send.** Enter sends a message to a working worker and queues it. **Ctrl+B** (`⌃B` on a Mac; also Alt+I where the terminal sends Option as Meta) stops the running request instead and starts the message at once, ahead of the queued ones; `submit WORKER_ID --task TEXT --interrupt` does the same from the CLI and MCP `submit_request` with delivery set to interrupt. No WIP commit is made: the worker, its session and a writer's partial changes stay as they are. **Ctrl+S** (Send now; `⌃S` on a Mac, also Alt+N; `submit … --now`, MCP delivery now) puts the message into the running turn instead, which goes on; it is disabled for a runtime that cannot take a message mid-turn, and Ctrl+B is disabled for a worker whose runtime ended its session at an earlier cancel. See [Coordinate workers](docs/coordinating-agent.md) and [Send now](docs/send-now.md).

**Archive.** A closed worker leaves the list but keeps its conversation. Press **Ctrl+Y** (or **F11**) to read it.

**Quotas.** Press **Ctrl+A**, or click **quotas** in the header (**%** in a narrow terminal), to see what is left of every plan and balance at once: Claude Code, Codex, GitHub Copilot, OpenCode Go and OpenRouter, each with what is left, the reset in local time, the age of the value and its status. `better-orchestrator quotas --table` prints the same as a table. OpenCode Go and OpenRouter need their API key in the macOS Keychain: store it with `better-orchestrator quotas set-key opencode-go` or `… set-key openrouter`, which asks for the key without echo.

**Automatic clean-up.** In **F9** prefs, *Close finished workers* archives finished workers after a delay. The automatic close keeps worktrees. Closing a worker by hand (F1, `close`, MCP `close_worker`) removes the worktree and branch of a writer that holds nothing (ignored files such as build output are deleted with it and listed in the answer), and of a writer whose commits `origin/main` provably holds and whose worktree has no other file, ignored ones included. A [writer’s local output](docs/coordinating-agent.md#local-writer-output) in `.bo-out/` keeps the worktree and branch even when Git ignores it. Press **F6** on a worker, live or archived, to review and remove its worktree.

The [full reference](docs/reference.md) has the details.

## First steps

Follow the [getting-started guide](docs/getting-started.md) to start a worker, follow its progress, and read its result.

## Guides and reference

- [Cheat sheet](docs/cheat-sheet.md) for keys and common commands.
- [How it works](docs/how-it-works.md) for workers, sessions, and local state.
- [Coordinating agent guide](docs/coordinating-agent.md) for the CLI and MCP workflow.
- [Full reference](docs/reference.md) for TUI controls, private sessions, reviews, and permissions.
- [Documentation screenshots](docs/screenshots.md) for contributors updating the TUI.

## License and security

Better Orchestrator is licensed under the [Apache License 2.0](LICENSE). Report security issues privately as described in the [security policy](SECURITY.md).
