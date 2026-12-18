# Better Orchestrator

## Agent skills

### Issue tracker

When reading or publishing specs and tickets, follow the [local Markdown tracker conventions](docs/agents/issue-tracker.md).

### Triage labels

When setting a ticket’s status, use the [triage labels](docs/agents/triage-labels.md).

### Domain docs

Before working on project behavior or terminology, read the [domain documentation guide](docs/agents/domain.md).

### Coordinating agents

When changing behavior, a command, an option, or an MCP tool, update [the coordinating agent guide](docs/coordinating-agent.md) in the same commit.

## Checks

`scripts/check.sh` runs gofmt, go vet and all tests; `--fast` stops after vet; timing and shards: last paragraph of [Build and run](docs/reference.md#build-and-run). The hooks in `.githooks` run it before each commit (`--fast`) and before each push that changes Go code. A push skips the check when exactly the same tree passed the full one within the last day; `scripts/check.sh` without options always tests. In a fresh clone, enable them once with `git config core.hooksPath .githooks`.

## Update the shared service after a push to main

This is a maintainer procedure. It applies to the maintainer's setup, where a shared service (`better-orchestrator serve`) runs from the main checkout. The main checkout is the first path of `git worktree list`. The service runs that checkout's `bin/better-orchestrator` and keeps the code it started with. After every push to `main`, fast-forward the main checkout, then run its update script yourself. The owner does not restart the service by hand:

```sh
"$(git worktree list --porcelain | sed -n '1s/^worktree //p')/scripts/update-service.sh"
```

It rebuilds the binary and restarts the service only while every worker is ready, failed or closed. Exit code 2 means workers are busy and nothing was restarted. Then run it again in the background with `--wait`, which waits for them for up to two hours. Report the new pid, or the busy workers, in one line. The script refuses to run from a worktree, because the service never runs a worktree's binary.

## Cleanup after a push to main

For sessions in temporary worktrees, once the remote's `main` holds their last commit (for a squash or rebase merge, check the merged PR; keep later local commits and pending changes): Claude follows its global rule `git-workflow`; other agents stop the tests, services and terminal tabs they started, remove their temporary directories and binaries, and remove their worktree last (a Codex-managed one with `archive_worktree`, a manual one with `git worktree remove` from outside it), after checking it for untracked files and use by other sessions. In this repo, always leave the shared service and its state directory alone, and preserve the main checkout and shared worktrees. Name any resource left behind with its exact path and the reason.
