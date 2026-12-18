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

`scripts/check.sh` runs gofmt, go vet and all tests; `--fast` stops after vet. The full check aims at under 12 minutes on an Apple Silicon Mac without outside load (it took about 25 when every package ran its tests one after the other): the tests of `internal/core` run in parallel, and the integration tests run in four processes at once (`CHECK_INTEGRATION_SHARDS=1` runs them in one, for a failure that only a shard shows). A test that waits for something polls with a short tick and a long upper bound (`eventDeadline` in `integration`), and one that proves a process ended gates it on a file the test creates afterwards instead of sleeping. The hooks in `.githooks` run it before each commit (`--fast`) and before each push that changes Go code. A push skips the check when exactly the same tree passed the full one within the last day; `scripts/check.sh` without options always tests. In a fresh clone, enable them once with `git config core.hooksPath .githooks`.

## Update the shared service after a push to main

This is a maintainer procedure. It applies to the maintainer's setup, where a shared service (`better-orchestrator serve`) runs from the main checkout. The main checkout is the first path of `git worktree list`. The service runs that checkout's `bin/better-orchestrator` and keeps the code it started with. After every push to `main`, fast-forward the main checkout, then run its update script yourself. The owner does not restart the service by hand:

```sh
"$(git worktree list --porcelain | sed -n '1s/^worktree //p')/scripts/update-service.sh"
```

It rebuilds the binary and restarts the service only while every worker is ready, failed or closed. Exit code 2 means workers are busy and nothing was restarted. Then run it again in the background with `--wait`, which waits for them for up to two hours. Report the new pid, or the busy workers, in one line. The script refuses to run from a worktree, because the service never runs a worktree's binary.

## Cleanup after a push to main

This is a maintainer procedure for sessions that work in temporary worktrees. Once the task is complete and its changes are on the target remote’s `main` branch, clean up this session’s resources before the final response.

1. Check the current state of `origin/main`, or the target remote’s `main`. Verify that it contains the session’s last commit. For a squash or rebase merge, verify the merged PR, its final head commit, and the merge result on the remote. Preserve later local commits and pending changes.
2. Stop tests, services and terminal tabs started by this session, and remove its temporary directories and binaries. Leave the shared service and its state directory alone.
3. Clean up the temporary worktree last. First check for untracked files, ignored files worth keeping, and use by other sessions. Archive a Codex-managed worktree with `archive_worktree`. Remove a Git worktree created manually for the session with `git worktree remove` from outside it. Preserve the main checkout and shared worktrees.
4. Verify what was removed. For any session resource left behind, give its exact path or device ID and the reason in the final response.
