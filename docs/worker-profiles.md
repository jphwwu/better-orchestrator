# Named worker profiles

`--project-only` is a [start-only restriction](worktree-commands.md#project-access). A profile cannot enable or relax it. Clear incompatible grants and repeat any intended read directories explicitly at start.

Save settings you use regularly under a profile name. Profiles store runtime, role, kind, model, reasoning effort and read paths (`--read-path DIR`, repeatable; an empty value clears them). Profiles can grant GitHub reads for named repositories with repeatable `--github-read OWNER/REPO`. An explicit list at start replaces the profile grant. For writing workers they can also store `--check COMMAND` (repeatable; `--no-check` clears them), the commands the service runs after each request and before any review (see [check a writer's work](coordinating-agent.md#check-a-writers-work-before-the-review)), and `commit` (`auto` or `never`) and `commit_convention` (see [Commit settings](#commit-settings)). They can also store one to three independent reviewers for a writing request, finding verification, an optional verifier, and a correction limit. The shared service and private MCP sessions read `worker-profiles.json` from the same private state directory, normally `~/.better-orchestrator`. Existing profiles load as before. Older services reject files with the new review block and leave the file intact.

## CLI

Use `profile save NAME --mcp-server SERVER` or `profile edit NAME --mcp-server SERVER` to save a Codex profile's MCP server selection. Repeat the flag to select more servers. The supplied list replaces the profile's previous selection. `--mcp-server ""` saves a selection with no servers. A profile without a selection uses the Codex defaults. An explicit start selection replaces the profile's selection, including an explicit empty list. `profile show` and `start --preview` show the saved and effective selections. The names are checked at start and again when the thread opens. A Codex reviewer or verifier of a writer started with the profile inherits the writer's selection, an empty selection included. [Choose MCP servers for a Codex worker](coordinating-agent.md#choose-mcp-servers-for-a-codex-worker)

```sh
better-orchestrator profile save implementer-reviewed --runtime codex --role writing \
  --reviewer-runtime codex --reviewer-effort high --correction-rounds 100
better-orchestrator profile save reviewer --runtime claude-code --role read-only --kind reviewer
better-orchestrator profile list
better-orchestrator profile show implementer-reviewed
better-orchestrator start --preview --profile implementer-reviewed
better-orchestrator start --profile implementer-reviewed --repo /path/to/repo --task "Implement the feature."
better-orchestrator start --preview --profile reviewer
better-orchestrator start --profile reviewer --repo /path/to/repo --task "Review the current changes."
better-orchestrator profile edit implementer-reviewed --correction-rounds 3
better-orchestrator profile edit implementer-reviewed --no-review
better-orchestrator profile remove reviewer
```

For Codex, prefer a family such as `--model astra`. The profile stores the family and each start resolves it against the current catalog. A full ID such as `gpt-6.2-astra` keeps that version.

Explicit start options override the corresponding profile settings. An explicit panel or reviewer runtime replaces the saved panel. `--reviewer-model` or `--reviewer-effort` alone changes only that field of a single saved reviewer. `--correction-rounds 3` changes the limit and retains the reviewers. `--verify-findings=false` disables verification for the request, and `--verifier` selects a verifier when verification is enabled. Use `start --no-review` to skip the whole review block. The preview resolves worker settings, approvals, and review without launching a worker. It reads the current Codex model catalog when a family is set. Empty model and effort values defer to runtime configuration.

Use `profile edit` to change the supplied fields. Pass an empty value such as `--effort ""` to clear a worker setting or `--no-review` to remove the review block. A saved correction limit requires a reviewer. The TUI worker details and the CLI and MCP list and status results show the selected launch profile and worker settings. Retrying an accepted submission ID returns its original receipt even after the profile changes.

A start applies its profile's review to the first request. Use `submit --worker WORKER_ID --task TEXT --profile NAME` to apply the profile to one follow-up. A Codex profile also supplies model and effort defaults to a Codex worker, which explicit options override; a profile for another runtime never sets a Codex worker's model. The worker keeps its runtime, role, and kind. The receipt lists mismatches and model settings skipped by other runtimes in `ignored_profile_fields`.

The comparison covers configured runtime, role, kind, no_questions, github_read, simulator_tests, read_paths, check_commands, env_file, allow_localhost, and mcp_servers. It uses recorded values. Check commands are trimmed and duplicate ports are ignored. Path spelling is compared without checking the filesystem, so another spelling of the same path can be reported. The comparison skips commit, commit_convention, and stall_after_seconds. The worker keeps its commit settings and continues to use its recorded stall override or the service limit.

After an accepted start fails, its request status shows the same recorded start settings as a running request. Inherited read paths of an independent reviewer are shown after the reviewer starts successfully.

Use `review REQUEST_ID --profile NAME` to apply the profile's review to an idle writer's finished request. To enable corrections this way, the caller must own the open writer and target its latest request, which must be outside an existing correction loop.

## Commit settings

Two profile fields tell a writing worker how to handle commits. Both are for writers; a read-only profile (`role` read-only) cannot set them, and a profile without a role applies them when the start is a writer.

- `commit` is `auto` or `never` (CLI `--commit`, MCP `commit`). `auto` is the default: the writer commits its work on its branch unless the task tells it not to. With `never`, the Git broker refuses `git commit` with a message naming the option, staging still works, and you commit from the worker's worktree. An explicit `commit` on the start wins over the profile's. A start that makes the worker read-only ignores the profile's `commit`; an explicit `commit` on a read-only start is an error.
- `commit_convention` is free text, for example `Conventional Commits, ticket key in the footer` (CLI `--commit-convention`, MCP `commit_convention`). Better Orchestrator adds it to the charter of a writer that commits (`commit: auto`), not under `never`. It is a profile field only, not a start option. It is kept to one line (whitespace and newlines collapse to single spaces) and to 2048 bytes; a longer text is rejected. The ticket key changes per task, so put it into the task; the convention says where it goes.

```sh
better-orchestrator profile save implementer --role writing \
  --commit-convention "Conventional Commits, ticket key in the footer"
better-orchestrator profile save preparer --role writing --commit never
better-orchestrator start --preview --profile implementer
better-orchestrator start --profile implementer --repo /path/to/repo --task "Ticket SAL-12: fix the parser."
```

Pass an empty value (`--commit ""`, `--commit-convention ""`) to `profile edit` to clear a field. `profile show`, `inspect_worker_profile` and the preview show both. See [who commits](coordinating-agent.md#start-and-follow-up).

## MCP

| Tool | Arguments |
|---|---|
| `save_worker_profile` | `name` and any of `runtime`, `role`, `kind`, `model`, `effort`, `commit`, `commit_convention`, `read_paths`, `github_read`, `check_commands`, `mcp_servers`, `max_credits`, `reviewer` |
| `list_worker_profiles` | None |
| `inspect_worker_profile` | `name` |
| `edit_worker_profile` | `name` and the settings to change. An empty string clears a worker setting, and `no_review: true` clears the review block. |
| `remove_worker_profile` | `name` |
| `preview_worker_start` | `profile` and any explicit overrides |
| `start_worker` | `profile`, `repository`, `task` and any explicit overrides |
| `submit_request` | `profile`, `worker_id`, `task` and any explicit overrides |
| `review_request` | `profile`, `request_id`, optional `submission_id` for [safe replay](coordinating-agent.md#run-budgets) and any explicit review overrides |

Use `profile save NAME --runtime copilot` to select Copilot CLI. Install the CLI and run `copilot login` before using the profile. See [Copilot CLI worker limits](worktree-commands.md#copilot-cli-workers).

For Copilot CLI workers, `profile save NAME --max-credits N` sets the default soft cap for each session (minimum 30). An explicit cap at start takes precedence. A start on another runtime leaves out the profile's cap. Edit with `--max-credits -1` or set MCP `max_credits` to -1 to clear it.

The `mcp_servers` field takes an array of names. Save or edit with `[]` to disable all servers for workers started with the profile.

The profile's `reviewer` object accepts the same fields as `start_worker`. The service returns a panel in `reviewer.reviewers`, including when the input uses the single reviewer fields. Use `no_review: true` with `start_worker` or `preview_worker_start` to skip the saved review for that start.

Pass these arguments to `save_worker_profile` to save a writing profile with a one-member panel and up to 100 automatic correction rounds.

```json
{
  "name": "implementer-reviewed",
  "runtime": "codex",
  "role": "writing",
  "reviewer": {
    "reviewers": [{"runtime": "codex", "effort": "high"}],
    "correction_rounds": 100
  }
}
```

## Worker questions

Use `profile save NAME --no-questions` or `profile edit NAME --no-questions` to make new workers proceed on their own and state their assumptions. The equivalent MCP field is no_questions. Set it to false in an edit to clear the saved field, or on a start to override the profile for that worker. The preview shows the resolved setting. See [runtime behavior](coordinating-agent.md#start-a-worker-that-proceeds-on-assumptions).
