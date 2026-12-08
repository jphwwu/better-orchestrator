# Better Orchestrator

Your chat agent hands coding tasks to Codex, Claude Code, and OpenCode workers while you watch them work, answer questions, and review approvals in one terminal UI.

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

Set up the runtimes you plan to use.

## Install

### Install with Go

```sh
go install github.com/jphwwu/better-orchestrator/cmd/better-orchestrator@latest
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

Then check the setup with `better-orchestrator doctor`, and restart the client: a running session does not pick up new MCP tools. `doctor` prints one line per check (the binary, the shared service, the MCP registrations of Claude Code and Codex, the installed runtimes) and, for a problem, the command that fixes it. It only reads; it changes nothing. See the [reference](docs/reference.md#check-the-setup-with-doctor).

For a private service per conversation, see the [private session setup](docs/reference.md#give-each-conversation-its-own-workers).

### Open the TUI

There is nothing to start by hand. The shared service starts in the background the first time your agent uses Better Orchestrator through the MCP registration, and so does any CLI command that needs it. To watch your workers, run this in any terminal:

```sh
better-orchestrator
```

If you built from a clone, use the absolute path to `bin/better-orchestrator`. To run the service in the foreground and see its log, use `"$BO_BIN" serve` instead.

### Update

Let active work finish and close the MCP clients. Then stop the shared service, install the new version and start it again.

1. Stop the shared service. Check that the PID belongs to Better Orchestrator before you stop it. With a custom state directory, read `service.pid` there instead.

   ```sh
   pid=$(cat ~/.better-orchestrator/service.pid)
   ps -p "$pid" -o command=
   kill "$pid"
   ```

2. Get the new version. If you installed with `go install`:

   ```sh
   go install github.com/jphwwu/better-orchestrator/cmd/better-orchestrator@latest
   ```

   If you built from a clone, run this in the clone:

   ```sh
   git pull --ff-only
   go build -o bin/better-orchestrator ./cmd/better-orchestrator
   ```

3. Reopen your MCP client. The new service starts on its first use.

The MCP registrations stay valid as long as the binary keeps its path. If it moved, remove the registration and add it again with the new path.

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
