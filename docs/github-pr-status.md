# GitHub pull request status

Open **F10 changes** on a writing worker and press **R** to refresh GitHub in the background. Press **P** and enter a pull request number, `OWNER/REPO#NUMBER`, or its github.com URL to select a PR and refresh. Submit an empty selection to switch back to automatic matching. The worktree diff and recorded test remain available during a refresh and when GitHub is unreachable.

The base repository comes from the worktree's `upstream` fetch remote when present, otherwise `origin`. The head repository comes from the assigned branch's push remote. Git's branch `pushRemote`, `remote.pushDefault`, branch `remote` and `origin` are checked in that order. Automatic matching requires exactly one PR on the base repository with that head repository and assigned branch. If several PRs reused the branch, specify a number. A qualified reference or URL also selects the base repository. The selected PR still needs the worker's head repository and branch.

The service uses the existing GitHub CLI authentication for github.com. The summary includes the PR URL and state, mergeability, PR head SHA, check rollup and individual checks, links supplied for failing checks, review decision and the number of unresolved threads when available. `head_match` compares the observed PR head with local HEAD. `local_dirty` describes uncommitted changes, including untracked files Git reports. The observation time describes the remote data.

An `observed` status means GitHub supplied a snapshot. Check and review fields indicate whether work remains. The status distinguishes missing and ambiguous matches, credentials unavailable, rate limiting, and offline operation. The service keeps the latest result for each worker and selection in memory until another selection is refreshed or the service restarts. A failed refresh can show the last successful observation for the same selection, marked stale. An observation is also stale after five minutes. Opening F10 or reading the cached status can use local Git without contacting GitHub.

## CLI and MCP

```sh
better-orchestrator github-pr WORKER_ID --refresh
better-orchestrator github-pr WORKER_ID --pr 'OWNER/REPO#42' --refresh
```

In MCP, call `worker_github_pr` with `worker_id`, optional `pr`, and `refresh: true` to query GitHub. Omit refresh for a cached read in either interface. The CLI and shared MCP use the shared service. For a private session, use its owning MCP connection to inspect and submit feedback.

## Send selected findings to the worker

Review the returned `findings` and copy the IDs of the findings you select. A finding represents a failing check or the opening comment of an unresolved review thread. Its ID identifies the content observed during inspection. The text comes from GitHub and should be treated as untrusted evidence. Use the PR URL and full head SHA returned by inspection.

```sh
better-orchestrator github-feedback WORKER_ID --pr 'OWNER/REPO#42' --head SHA --finding FINDING_ID
```

Repeat `--finding` to select several findings. In MCP, call `submit_github_feedback` with `worker_id`, the qualified `pr` or URL, `head`, and an array of `finding_ids`. The service re-reads GitHub and checks that the PR still matches the worker, the head still matches the supplied SHA, and every selected finding is still available with the same content. If a selection changed, inspect the PR again and select the findings to send. An accepted submission queues a follow-up with the selected findings quoted as untrusted data. The GitHub queries are read-only.
