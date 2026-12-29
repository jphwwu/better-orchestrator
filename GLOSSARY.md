# Better Orchestrator glossary

## Roles

**Coordinating agent**

The agent that starts workers on the user’s behalf and sends them tasks and follow-up questions.

**Worker**

An agent started by the coordinating agent. The user and the coordinating agent can both follow its work and address it directly.

**Project access**

The files, tools and services a worker can use. The access report describes the resolved settings before launch. In project-only mode the service also checks the runtime policy before sending the prompt. [Limits and supported runtimes](docs/worktree-commands.md#project-access)

**Native subagent**

A subagent Claude starts on its own. Better Orchestrator observes its lifecycle through Claude Code hooks, and Claude retains control of its execution.

A native subagent is `running` from its start, `finished` after its stop, and `unknown` when it has sent no event for two hours without stopping, for example because its Claude session ended without a stop event.

**Worker runtime (runtime)**

The local coding agent that executes a worker’s requests, selected at start. Supported runtimes are `codex`, `opencode`, `claude-code` and `copilot`. The model and worker kind are separate choices.

**Model provider (provider)**

The service that hosts the model a runtime uses, such as OpenAI or GitHub Copilot. A runtime can use several providers, and a provider is not a runtime: a worker that uses a GitHub Copilot model through OpenCode runs on the `opencode` runtime, not on the Copilot agent.

**Copilot CLI (runtime `copilot`)** _(agreed December 10, 2026)_

The worker runtime that runs GitHub's Copilot CLI itself (`copilot --acp`), as opposed to a GitHub Copilot model used through OpenCode. "GitHub Copilot" stays the name of the **model provider**. _Avoid_: Copilot agent, Copilot runtime for the provider.

**Worker owner**

In the shared service, the conversation that receives the worker's finished requests. Better Orchestrator recognizes a Codex thread or a Claude Code session by its hashed ID. The recognized conversation that started the worker or last sent it a request owns it. Sending a request from another recognized conversation transfers the worker and its undelivered results. Requests from the TUI or an unidentified caller preserve the current owner. The label of the owner's section is the directory name unless the coordinating agent set a **conversation label** (`start --conversation-label`, MCP conversation_label) or the user renamed the conversation with F7 on its header; an explicit label applies to all the conversation's workers, old and new, and a caller that sends only a directory name never replaces it. An idle worker without an owner can be explicitly linked to the calling conversation with `claim` without starting a request.

Only the TUI sees owner IDs, through its snapshot. The coordinator socket serves no snapshot, and its worker list omits the owner, so a coordinating agent never learns another conversation's ID.

**Worker state**

What a worker is doing from the user's point of view, one of five, each with its own glyph so the states stay apart without color: `◉` needs you (a pending **approval** or **worker question**), `●` working (a request queued or active, or the worker canceling or closing), `✕` failed (its latest request failed), `◐` ready, unread (a reply the user has not read), `○` ready, read. When several apply, the first in this list wins: a working worker with an unread reply is working. Cards, the **Inbox** table and the worker sections take the current state from one classifier (`stateOf` in `internal/tui/worker_state.go`). An earlier unread failure is shown separately on the row, contributes to the session and section attention counts, and stays reachable with F3 until read. A completed request after a failure shows `completed` even after the earlier failure is read.

**Finished worker**

A ready worker with no active or queued request, pending approval or worker question, whose latest request was not failed or interrupted. A writing worker has no uncommitted files in its assigned worktree (ignored files do not count), or the directory is gone. Any remaining worker branch must already be in the history of its recorded base or qualify as a squash under the [archive rules](docs/reference.md#open-the-tui). A read-only worker's latest reply must have been delivered to its coordinating agent or read by the user. A finished worker is automatically archived after the configured wait (24 hours by default), except a writer of a run kept open. Its worktree stays available for reviewed cleanup. [Worker archive and preferences](docs/reference.md#open-the-tui)

**Run kept open**

One conversation's workers with one run label, after a writing worker of them was started with keep_run_open. Auto-close leaves its writers open; explicit close still works. [Auto-close and corrections](docs/coordinating-agent.md#auto-close-and-corrections)

**Worker section**

A collapsible part of the TUI worker list grouped by **Worker owner**, **Run label** or current state. Conversation and run sections show workers needing attention first. The state view has three sections derived from the **worker state**: Needs you holds `◉` workers and every worker with a reply or failure the user has not read, also while it works on; Working holds the other `●` workers; Ready, read holds the rest (`○`, and `✕` once the failure is read). A section header counts its working workers with `●` and its ready ones with `○`, the glyphs of their cards. Folds are separate for each tab and view. A folded section keeps its counts and attention markers.

**Worker name**

The label used to identify a worker on a repository. The user or the coordinating agent can rename a worker. A worker without a custom name uses its repository’s directory name.

**Run budget**

An optional limit and reservation per paid start, keyed by owner and run ID within one service. [Run budgets](docs/coordinating-agent.md#run-budgets)

**Run label**

An optional label workers can share when they contribute to the same run. Each worker stores its own label independently of its name and owner. [Worker runs](docs/worker-runs.md)

**Worker charter**

The standing instructions every worker receives from its runtime. The charter names the worker's role and repository and explains that its final reply to each request goes back to the coordinating agent without a Better Orchestrator command. A writing worker's charter also names its assigned worktree and branch and gives the rules for working there.

**Worker kind**

The label the coordinating agent can give a worker at start to describe its work, such as implementer, researcher, or reviewer. The worker role determines permissions.

**Worker profile**

A named set of user-local defaults for starting a **Worker**, covering the runtime, role, kind, model, reasoning effort, whether the worker should proceed on assumptions, **read paths** and **independent review** settings. Explicit options take precedence. A coordinating agent can also select a profile when sending a follow-up or requesting an independent review. [Named worker profiles](docs/worker-profiles.md)

**Read path**

A directory outside the worker's repository that the worker may read but never write, named at start (`--read-path`, MCP read_paths) or by its profile. The service resolves it to an absolute directory without links and refuses the home directory and its parents, dot directories under home, `~/Library/Keychains`, its own state and runtime directories, and directories that contain the repository. An external link must resolve outside home or into another read path named for the worker. Its target must also pass the same location rules. Dangling links and links to refused targets cause the service to refuse the read path. For OpenCode and Claude Code workers the operating system also denies reads in the **secret stores**, also through a link in a read path. Codex workers normally read every file anyway, so read paths add nothing for them. [Let a worker read outside its repository](docs/coordinating-agent.md#let-a-worker-read-outside-its-repository)

**GitHub read grant**

Permission given at worker start with `--github-read OWNER/REPO` or through a worker profile. The worker's `github_read` tool asks the service to read issues, pull requests, relationships and Projects in the named github.com repositories using the service's gh credentials. [GitHub reads](docs/worktree-commands.md#github-reads)

**Secret store**

A file or directory whose contents no OpenCode or Claude Code worker may read, denied by the operating system sandbox: `~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.config/gh`, `~/.docker`, `~/.kube`, `~/.netrc`, `~/.git-credentials`, `~/Library/Keychains` (readable for Claude Code, which signs in through it), whatever a link inside one of them leads to, and the service's state directories, apart from the worker's own worktree, Git directories and diff snapshot. A Codex worker granted GitHub reads also protects gh configuration directories and their linked files. [Secret stores stay unreadable](docs/coordinating-agent.md#secret-stores-stay-unreadable)

**Dependency cache**

The local Maven repository `~/.m2/repository` or Gradle's caches `~/.gradle/caches`, resolved with their links. Except with [project access](docs/worktree-commands.md#project-access), every worker may read them without a **read path**, in every role, and every OpenCode and Claude Code worker runs `unzip -l`, `unzip -p` and `javap` on files there without asking; a read-only worker runs nothing else, in a read-only host sandbox. Nothing there is writable, and the credential files next to them (`~/.m2/settings.xml`, `~/.m2/settings-security.xml`, `~/.gradle/gradle.properties`) are not part of them. [Dependency caches are readable without a read path](docs/coordinating-agent.md#dependency-caches-are-readable-without-a-read-path)

**Worker agent**

The OpenCode agent selected for a worker. Better Orchestrator configures a dedicated agent for each role and supplies the worker charter as its system text.

**User**

The person who interacts with the coordinating agent and its workers, grants approvals, and can cancel work.

**Session**

The service that one coordinating agent conversation owns. Only that conversation can start and address the session’s workers. The user supervises every running session in the TUI. The **shared service** started with `serve` is not owned by a single conversation and accepts any coordinating agent under the user’s account.

**Scope**

The Git repository the TUI is limited to with `tui --repo PATH`. It matches a worker whose repository is that checkout or one of its worktrees. A scoped view also hides workers that have been ready for more than 12 hours, as leftovers of an earlier run, and counts them in the header. F12 shows all repositories.

**Inbox**

The TUI's second screen next to the main screen, opened and left with Ctrl+L or a click on **inbox** in the header. Top to bottom it shows the **needs-you cards** of the selected session and scope, one table row per worker, grouped by the F2 view of the main screen with the same section headers and fold state, with the Claude subagents below under a heading for each conversation, and the selected worker's conversation at full width with the message input below it. Ctrl+F switches the table between all workers and those that need reading (a pending approval or question, an unread result, or work under way). The TUI remembers which screen was open and the table's filter.

**Needs-you card**

A card on the **Inbox** for one pending **approval** or **worker question**, oldest first. A card answers nothing itself, since typed text on the Inbox goes to the message input: **F4** opens the first card, and a click opens any card, in the review or the question dialog, whose keys decide.

## Integrations

**ACP**

Agent Client Protocol: the stdio JSON-RPC protocol through which the orchestrator runs an agent as a child process, streams its updates, and answers its permission requests.

## Conversations and history

**Conversation**

The exchange that the user and the coordinating agent share with one worker. Each question identifies its sender and the reply that belongs to it.

**Request**

A task or question addressed to a worker. When the coordinating agent submits one, it receives a request ID it can use to check progress or wait for the reply.

**Delivery**

The handover of a finished request — completed, failed, a startup failure, canceled, or interrupted by a service restart — to the coordinating agent that owns its worker. Only the receiver's explicit acknowledgment of a targeted wait or a delivery bundle marks the result delivered. The service checks the shared worker's nonempty owner or the private session ID at issue and confirmation. Status, text and restart responses leave the result pending. A request that finishes while no one waits stays undelivered until confirmation, also across a service restart, and a request that finishes while its worker has no owner, or whose bundle the former owner never confirmed, goes to the conversation that takes the worker over. Requests that finished before delivery existed count as delivered. The service refuses the waits of a client without bundles (an older build), which cannot confirm, and delivers nothing to it. Delivery is separate from the user's read state in the TUI. Pending worker questions and stalls come back to a conversation until it confirms them, independent of delivery. The user decides approvals in the TUI.

**Delivery bundle**

What one wait for any reply, or one wait for a run, returns: the finished requests, questions and stalls not yet confirmed, under one bundle ID. The receiver confirms a bundle by passing its ID on a later wait or to `ack` or `ack_delivery`. An unconfirmed bundle is returned again with the same ID and content, marked `repeat`, so a coordinating agent that already handled it can skip it. Questions and stall episodes confirmed by a single wait's ack drop out of the replay. If none of the entries remain, the service confirms the bundle and remembers its ID. Results that finish later go into a new bundle, and no result is in two bundles of one owner. The service keeps unconfirmed bundles and the confirmed IDs (7 days) in its state directory, so a restart or a resumed private session changes nothing. A targeted wait can confirm the same results, questions and stall episodes. A confirmed result remains in any bundle already issued. A bundle file the service cannot read at its start is skipped with a note in `service.log`; the service still starts.

**Ack ID**

A persisted identifier for the events a targeted wait returned for a conversation. It can cover one finished result, pending questions or stall episodes, including also_stalled. It reserves no events against bundle delivery. Outstanding result IDs remain valid until confirmed. Confirmed IDs and unconfirmed targeted IDs covering only questions or stalls normally expire after seven days. A confirmed ID stays while its leftover bundle file cannot be removed, so a failed removal cannot replay acknowledged work. [Confirm receipt](docs/coordinating-agent.md#confirm-receipt)

**Delivery mode**

How a message to a worker is sent: `queue` (the default) waits behind the worker's running request; `interrupt` stops the running request and starts the message at once, ahead of the queued ones. The stopped request ends canceled with the cancel action `interrupt`, makes no WIP commit and keeps the worker, and its runtime session where the stop keeps it; it gets no check and no review. `now` (**Send now**) puts the message into the running turn, which goes on; it records no request and becomes a step of the running one. Not to be confused with **Delivery**, the handover of a finished request.

**Runtime record**

The runtime's own account of a request's conversation, which the service keeps when the request is canceled, restarted or fails, so a stall can be analysed afterwards with `diagnose`: for OpenCode a sanitized session export in `runtime-records` of the root state directory (removed after 7 days, or oldest first above 1 GB in all; closing a worker removes none), for Claude Code the path of its transcript. Codex has none. Not to be confused with a request's record, the service's own file for it.

**Interrupt and send**

Sending a message with delivery mode `interrupt` (Ctrl+B followed by Enter in the TUI, `submit --interrupt`): the worker's running request stops and the message starts at once in the same worker and runtime session. A worker whose runtime ended its session at an earlier cancel refuses it, and the TUI shows it disabled; OpenCode keeps its session on a stop, like Codex and Claude Code, and so does a read-only **Copilot CLI** worker. The message goes out only after the runtime answered the stopped prompt; what the runtime still reports until then belongs to the stopped request. The request it stopped ends canceled, without a WIP commit, check or review. When the stop ends the runtime session after all (the stopped request was stalled, or the runtime did not answer the stop) and the next session does not resume it, as Codex and Claude Code never do, the new request starts in a new session with only excerpts: a **context loss**, which its receipt or status reports with the stopped request to resend; the service never resends it on its own.

**Send now**

Sending a message with delivery mode `now` (Ctrl+S in the TUI, `submit --now`): the message goes into the turn the worker is running, which goes on. A runtime that cannot take a message mid-turn refuses it. The service records the message only once the runtime confirmed it; without that confirmation the outcome is unknown and nothing is recorded. A runtime can still confirm such a message later, while the request runs (**confirmed late**): the service then records it once, as a step marked `confirmed_late`, before the request's reply is delivered, and never sends it again by itself. A read-only **Copilot CLI** worker confirms a message by the `user.message` with its text, and its request ends only after Copilot answered every prompt of it. The service can send such a message itself (sender `service`): the request for the result at a **Step limit**.

**Step limit**

The number of steps (`max_steps`) after which the service asks a read-only worker once, by **Send now** with sender `service`, to answer with its result so far. Only a runtime that keeps such a message in the running turn is asked (Codex); for the others, which might run it as a turn of its own, and for a runtime that cannot take it at all, the request records a notice instead. Nothing is canceled and no turn is added. The request's `step_limit` says when it was reached and whether the worker was asked (`asking`, `asked`, `not_asked`, `unknown`). [Limit the steps of a read-only worker](docs/coordinating-agent.md#limit-the-steps-of-a-read-only-worker)

**Message sent now**

A message that went into a request's running turn by **Send now**. It is a step of that request (kind “message sent now”, listed under `sent_now`), not a request of its own, and the request's review checks the work against it as a later instruction. **Carried messages** are the messages sent now into a request that an **Interrupt and send** stopped: the interrupting request gets them after its task, marked as older than it, so its own text overrides them. A retry or restart of a request repeats its messages sent now as later instructions and keeps carried messages before its task.

**Cancel source**

Who stopped a canceled request: the user in the TUI, a coordinating agent (with its conversation's label), or the service on its own (an intervening request, a review timeout, a writer canceled or failed before its reviewers started). A request stopped by a message with delivery mode interrupt records the sender of that message as its source, with the action `interrupt`. The service derives it from the connection the cancel arrived on, never from a field the client sends, and records it when it accepts the cancel. A request recorded before the source was kept shows it as unknown. A close that stops work records the closer as the source.

**WIP commit**

The single commit "WIP: <worker name> (canceled)", "(failed)" or "(restarted)" that saves a canceled, failed or restarted writer's remaining changes, tracked and untracked but not ignored, on the worker's branch. The service makes it through the Git broker after the runtime has stopped, and the broker records it with the request whose work it saves. A writer started with `--commit never`, a worktree without changes, a cancel with `--no-wip`, a read-only worker, and a merge, cherry-pick, revert, rebase or bisect in progress get none. `git reset --soft HEAD~1` drops it and keeps the changes; the Git broker runs that one reset for a writer once, only while HEAD is exactly the commit the service recorded, never by its subject.

**Dissolving the WIP commit**

Dropping the service's **WIP commit** with `git reset --soft HEAD~1` as a command of its own, so its changes stay staged and the worker commits them with a proper message: a restarted worker is told to do so, and a writer's next request may. The Git broker runs it once, only while HEAD is the WIP commit it recorded. A WIP commit the broker could not record cannot be dissolved; `wip_message` says so, and a restarted worker commits on top of it.

**Request acceptance**

An assessment of a finished writing request against the current worktree, recorded checks, tests and required independent review. A ready assessment leaves the final decision to the coordinator. Inspecting it does not acknowledge the worker's reply. [Inspect the evidence](docs/coordinating-agent.md#supervise-and-inspect)

**Request revision**

The state of the checkout a request starts from. The worker sees the commit at HEAD and, when the checkout has uncommitted changes, a hash of those changes. The request also records a tree ID for the checkout's content so a test or review can still match after the worker commits the same files.

**Independent review**

A review that the coordinating agent requests for a writing **request**. A **review panel** of separate read-only workers in the same service reviews a snapshot of the implementation against its comparison base, and the result records the revision, findings and verdict.

**Review coverage**

The item-by-item claims of an independent reviewer against the sources in the captured snapshot. The service checks the cited lines and records the sources separately from the claims. [Review coverage](docs/coordinating-agent.md#review-coverage)

**Review panel**

One to three reviewers that review the same snapshot of one writing **request** in parallel, each with its own runtime, model and **reviewer focus**. The verdict is `findings` if any reviewer reports findings, `clean` if the capture is complete and every reviewer returns clean, or `incomplete` otherwise. **Finding verification** can yield `clean after verification`.

**Reviewer focus**

The first area a **review panel** member is asked to examine. The choices are `general` (the default), `correctness`, `tests` and `security`, and every reviewer can report any actionable finding.

**Finding verification**

An optional step after an **independent review** with findings in which one read-only verifier tries to refute each finding against the reviewed snapshot. Completed verification records `confirmed` or `refuted` with a reason for each finding and forwards only confirmed findings to a **correction round**. When the capture and all reviewers are complete and every finding is refuted, the verdict is `clean after verification`. Incomplete verification retains the `findings` verdict and all findings remain eligible for correction.

**Dismissed finding**

A finding of an **independent review** that the owning **coordinating agent** or the user in the TUI has marked as not applying, with a reason, before a **correction round** sent it. A correction round never sends a dismissed finding; when none are left, the loop stops with `dismissed`. The finding stays visible in the review with its reason and who dismissed it.

**Correction round**

One follow-up **request** to the original writing **worker** to address actionable findings, followed by a fresh **independent review** of its changes. The **coordinating agent** can authorize a finite number of rounds for a writing request.

**Submission ID**

A unique ID the coordinating agent can supply when starting a worker or sending a follow-up. Resubmitting the same request with this ID returns its original receipt.

**Startup failure**

A request whose OpenCode or Claude Code runtime could not start — a missing CLI, an incompatible version, or an unavailable model. These runtimes are prepared at start. The request is still accepted and recorded: its receipt returns immediately, and `status` and `wait` report the cause. The worker itself never appears in the list, and a retry with the same submission ID replays the original receipt. Codex is not prepared at start: it opens its session with the first request, so the worker is listed normally, and a missing binary or a rejected model fails that first request, with the cause in `status` and `wait`.

**Failed request**

A request that ended with an error after its worker had started, for example because the model provider rejected the first prompt. The worker stays listed as `ready` and shows the first line of the error. The user can retry the request, restart it with another model, or close the worker; `status` reports the error and `can_retry`. A retry or restart submits the same task as a new request in the same worker and worktree. This differs from a **startup failure**, where the worker never appears.

**History problem**

A part of the recorded history that a service start did not restore, either an unreadable record file or a **set-aside worker**. The start continues. `service.log`, `doctor` and the TUI header name the worker, the affected records and the reason. The files stay in place for a later, fixed build. A state directory error or a failure to finish a pending write or migrate the history can stop the start. `serve --check-history` reads the history without starting a service or changing files. In code `core.HistoryProblem`.

**Set-aside worker (loaded closed)**

A worker whose records disagree, or that a record which cannot be read names, loaded closed at the service start instead of stopping the start. Nothing records it again, no cleanup acts on its worktree, branch or stored sessions, and its requests count as delivered; it shows as a **history problem**. Not to be confused with a worker closed by the user or the service.

**Group**

An expandable section of a worker’s history containing one tool call, its output, and its result. The TUI calls a group a step where it counts them. A group of a shell command (an exec step) also has a **step outcome**.

**Step outcome**

What became of an exec step, in the request history and the TUI: `ran`, `refused_by_policy` (policy refused the command without asking the user; the outcome reason says why), `denied_by_user` (the user denied its **approval**) or `failed` (it ran and failed, including a sandbox denial while it ran). A step that is still running or was canceled has none. The compact step summary counts `failed_steps` (outcome `failed`) and `denied` (commands that did not run, refused or denied, and denied approvals that belong to no exec step).

**Likely sandbox failure**

A failed command or tool whose output or recorded denials suggest a sandbox restriction. The coordinator's step summary counts these under `sandbox_failures` and marks their details with `likely_sandbox: true`. The heuristic can also match failures with other causes, such as a DNS outage. [Step summary fields](docs/coordinating-agent.md#supervise-and-inspect)

**Thinking block**

An expandable section of a worker's TUI history containing reasoning or a summary supplied by the provider. The request summary counts tool steps only.

**Request summary line**

The line that stands for a finished request's **groups** in the conversation, between its task and its reply, for example `▸ 9 steps · 52s · tests ✓`: the number of groups (one step is one group), how long the request ran, the result of its latest recognized test run, and `N failed` (exec steps that ran and failed) and `N denied` (commands refused by policy or denied by the user, and other denied approvals). Expanding it shows the groups; the active request is never folded.

**Approval**

The user’s permission for a specific worker to perform the displayed step once with the requested elevated rights. A **worktree command** needs none, and a command a **command grant** covers is allowed without asking. Approvals are disabled by default for all runtimes. A writing worker can opt in with CLI `--ask-approvals` or MCP `ask_approvals: true`. A worker with approvals disabled receives an immediate denial for a step that requires permission and reports it in its reply.

**Command grant**

The user's permission for one writing worker with approvals enabled to run a class of shell commands without asking, given with **Allow for this worker** in the approval review. The class is a pattern of literal command words, optionally followed by `*` for any further arguments (`swift test *`), matched against the parsed words of a single command in the same directory, never against a string prefix. It ends with the request it was given in, also on cancel and close, and is never saved. A command that can leave the worktree (shell operators, redirections, network clients, git, launchers, paths outside the worktree) cannot be granted. A grant adds no rights: OpenCode and Claude Code run a covered command in the same sandbox as Allow once, and Codex declines its escalation and runs it inside the Codex sandbox. [Command grants](docs/worktree-commands.md#command-grants)

**Trusted commands**

A repository's list of command grant patterns in `.better-orchestrator/trusted-commands`, read from the commit a writing worker's worktree was created from, so a worker's edits never count. The patterns apply to writing workers with approvals enabled. The user confirms the list once per repository and runtime when the review of a command it covers shows it; the confirmation names the list's SHA-256, so a changed list asks again.

**Simulator test list** _(built December 10, 2026)_

A repository's list of `xcodebuild` test patterns in `.better-orchestrator/simulator-tests`, read from the commit a Codex writer's worktree was created from, so a worker's edits never count. A Codex writer started with `--simulator-tests` (MCP simulator_tests, a profile field) gets the tool `worktree_simulator_test`; the service runs a command the list covers itself, in the **Host sandbox** for simulator tests, with a **Heavy command** slot and without any confirmation. Lines with other programs, `simctl` or `xcrun` are ignored with their reason. [ADR 0013](docs/adr/0013-simulator-tests-for-codex-writers.md)

**Worktree command**

A writing worker's command that can proceed without an approval. Recognized reads run inside the worker's sandbox. The **Git broker** handles supported staging and commits on the worker's own branch. Builds and tests also run without an approval in the Codex sandbox, which blocks the network, and for OpenCode and Claude Code in the **Host sandbox**. [Commands inside the worktree](docs/worktree-commands.md)

**Git broker**

The part of Better Orchestrator that validates a worker's staging, commit and assigned-base merge commands, runs Git in a separate sandbox, and returns Git's result to the worker. It verifies the assigned branch and limits Git writes to the metadata needed to stage, commit and merge there. [Git metadata of the own branch](docs/worktree-commands.md#git-metadata-of-the-own-branch)

**Check**

Shell commands (`--check`, MCP `check_commands`, a profile field) that the service itself runs in a writing **worker**'s worktree in the **Host sandbox** after each of the worker's **requests** completes and before any **independent review** starts. A command that exits non-zero or runs past its time limit fails the check. Inside a **correction round** loop a failed check goes back to the same writer as the next round and the review starts only after a passing check; otherwise the request ends with the failed check and its `review_outcome` says the review did not run. The result is the request's `check`. Decided on December 10, 2026. [Check a writer's work](docs/coordinating-agent.md#check-a-writers-work-before-the-review)

**Required case**

A versioned command, input and expected output set by the coordinating agent before a writer starts. The service compares the command's output with the stored expectation as part of the **Check**. [Set required cases](docs/coordinating-agent.md#set-required-cases-before-a-writer-starts)

**Nested repository**

A repository below a writing worker's worktree root that Git would discover: an entry named `.git` in any letter case, other than the worktree's own, or a directory with the bare layout of a repository (a valid `HEAD` next to `objects`, `refs` or `commondir`). The latter alone is an embedded repository, in code `sandbox.EmbeddedRepository`. Its configuration was written by the worker, so Git commands that meet it would run worker code outside every sandbox. Better Orchestrator moves it out of Git's sight after each tool call and at the end of a request (the quarantine, `sandbox.QuarantineNestedRepositories`), and the Git broker and the request revision refuse while one exists. The quarantine also replaces a symbolic link that leads out of the worktree to a repository or to a place where workers can write; such links do not make the broker or the revision refuse. [Nested repositories](docs/worktree-commands.md#nested-repositories)

**Host sandbox**

The separate sandbox in which Better Orchestrator runs a writing OpenCode or Claude Code worker's shell command itself, instead of the runtime. It has no network, reads only the worktree, the worker's private temporary and cache directories, the repository's shared Git directory, system and toolchain resources and the Go and SwiftPM caches (not the user's Git or Go configuration), writes only the worktree and those private directories, does not see the user's temporary directory, and cannot reach the iOS Simulator. A command runs there without an approval. If the run fails and Seatbelt reported a denial (or the denial log stayed incomplete, or the runner failed), a worker with approvals enabled can ask to run it again in the runtime's own profile through a **Host sandbox denial**. With approvals disabled, the original result reaches the model immediately. A successful run always keeps its result. Decided on December 2, 2026. OpenCode and Claude Code writing workers route their foreground commands through it (`sandbox.RouteRuntimeShell`); commands that visibly need the network or a simulator, and background commands require permission. Claude Code receives the result as the command's own tool result. OpenCode 2.5 receives it as the result of Better Orchestrator's own shell tool, OpenCode 2.4 and OpenCode's own shell as quoted tool output in a follow-up prompt ([ADR 0012](docs/adr/0012-opencode-shell-tool.md)). [ADR 0009](docs/adr/0009-network-boundary-for-worker-commands.md), [Host sandbox](docs/worktree-commands.md#host-sandbox)

**OpenCode shell tool**

The MCP tool `shell` of the server `better_orchestrator` (the model sees `better_orchestrator_shell`) that Better Orchestrator offers an OpenCode 2.5 worker with a shell. Its call runs the command the way OpenCode's own shell permission requests are routed, in the **Host sandbox** or through the **Git broker**, and returns the result with the real exit code as the call's own result, so the other calls of the step keep running. A command that needs an approval does not run; the result sends the model to OpenCode's own shell. A call of a canceled request, or one that arrived before the running request started, runs nothing. [ADR 0012](docs/adr/0012-opencode-shell-tool.md)

**Env file**

A file of `KEY=VALUE` lines (`--env-file`, MCP env_file, a profile field) whose variables the service sets for the commands it runs itself for a writing **worker**: its **Check**, and for OpenCode and Claude Code its **Host sandbox** runs. The service checks the path at start, keeps only the path and reads the file again at each command; values of at least eight bytes and shorter credential words are masked in what those commands print. Commands in a runtime's own sandbox and Codex's own commands get none. Decided on December 10, 2026. [Give a writer a test database](docs/coordinating-agent.md#give-a-writer-a-test-database)

**Localhost port**

A TCP port on localhost (`--allow-localhost`, MCP allow_localhost, a profile field) that the commands the service runs itself for a writing **worker** may connect to, for example 5432 for a test database. The **Host sandbox** otherwise keeps the network closed; Seatbelt's localhost also covers the Mac's own interface addresses on the port. Decided on December 10, 2026. [Give a writer a test database](docs/coordinating-agent.md#give-a-writer-a-test-database)

**Host sandbox denial**

An approval a writing worker with approvals enabled can open after a failed run in the **Host sandbox**. It applies when Seatbelt reported a denial, could not confirm that it reported every denial, or the runner failed. It shows the command, the denied hosts, paths or services and the exit code, and asks whether the runtime may run the command once more in its own sandbox, with the network (Allow once, or Allow for this worker where the command is grantable). Deny gives the worker the first run's result. In code `runtime.HostSandboxDenialKind`, built by `runtime.HostSandboxDenial`. [Routing and results for Claude Code](docs/worktree-commands.md#routing-and-results-for-claude-code)

**Worker question**

A structured input request from a worker during an active request. The user can answer in the TUI while the question is pending. The coordinating agent of the worker’s conversation or private session can also answer, as can any conversation for an unowned worker. A secret question requires the TUI. The first answer goes to the waiting request, and the history records who sent it. Runtimes that support it, such as OpenCode ACP forms, can also be declined, which tells the worker to continue without an answer. A form the TUI cannot present, such as one with a nested object, is declined automatically and appears in the request as a declined question.

**Native session**

The session a runtime stores persistively under its own identity, such as an OpenCode ACP session. A worker records its current session as soon as the runtime creates it, together with any superseded sessions whose deletion is still pending. Recovery retries those deletions when a replacement opens. A failed start and a closed worker delete every session they own, and a restart retries the deletions that failed. The orchestrator never deletes a session it has not recorded.

**Session resume**

Continuing a worker's recorded native session after a service restart, so the model keeps its full context and the first request carries no excerpts. Only the first session a recovered OpenCode read-only worker opens resumes, and the session such a worker opens after a cancel whose OpenCode process Better Orchestrator had to end; the same holds for a read-only **Copilot CLI** worker, which restores its session with `session/load` only once its previous Copilot process is gone and sets its model, effort and permissions again. Any other reopen, a cancel of a stalled request included, starts a fresh session with excerpts. A session the runtime reports as not found is deleted afterwards; after any other failed resume it stays recorded, so a later restart can resume it.

**Model silence**

The state of an active request whose runtime has sent no event for the silence threshold (2 minutes by default) since its prompt went out, while no command runs and nothing waits for the user. The worker's latest activity and `status` show it; Better Orchestrator never fails a request for it. Any event from the runtime ends it.

**Progress check**

A hint that a foreground tool has gone an interval without observable progress. It has its own episode and receipt. [Check progress](docs/coordinating-agent.md#check-progress)

**Stalled request**

A working request whose model silence has lasted longer than its stall limit (10 minutes by default; set per start, profile or with `BETTER_ORCHESTRATOR_STALL_LIMIT`, `0` turns it off). Stalled is a field next to the status, not a status: the request stays working, and the service never fails or restarts it. A pending question or approval and a running command never stall a request. Each stall episode ends with the next runtime event and comes back to a conversation's waits until the conversation confirms it with the ack ID of the wait or bundle that returned it; a wait on several requests lists the other stalled ones in also_stalled. A stalled request reads `stalled` as its state word in the TUI and in `ps`. _Avoid_: hung request, timeout.

**Rate-limited request** _(agreed December 10, 2026, not built yet)_

A working request whose provider refused further model calls until a reset time it named. It is a state of its own ("rate limited until 14:05"), not a **stalled request**, and wakes a conversation's waits like a stall. The runtime never switches the model on its own because of it. _Avoid_: stall, provider hang.

**Quiescent run** _(agreed December 10, 2026, built December 11, 2026)_

A **run label** in which nothing works any more: no running request, review, verifier or correction round, no correction hold and no queued follow-up. `wait --run LABEL --until-quiescent` returns once the run is quiescent, or at once on a worker question, a stall, a rate limit or a failure. A confirmed but unanswered question, a confirmed stall or a pending approval keeps the run busy; MCP `wait_for_run` does the same with until_quiescent.

**API-price equivalent** _(built December 11, 2026)_

The dollar amount Claude Code reports for a request (`total_cost_usd`, as `api_price_equivalent_usd`), computed by Claude Code from the tokens at API list prices. It is shown with that label next to how the worker is billed (subscription or API key), never as a measured bill: on a subscription nothing is billed per request. Claude Code's total is cumulative for the session, so a request shows the difference to the end of the request before. OpenCode's own dollar figure is shown as "estimated by OpenCode" (`runtime_cost_usd`), never as measured. _Avoid_: cost, measured cost.

**Cost record** _(built December 11, 2026)_

What one request used, as its runtime reported it: tokens (input including the cached part, cached input, output), where the runtime gives one a dollar figure labeled as an **API-price equivalent** or as the runtime's own, and a state. It is stored with the request, shown in `cost` of `status`, `wait` and `list_workers` (`latest_request_cost`), and survives a restart. A request's **cost total** adds its reviews, verifiers and correction rounds; a **run** sum adds the root requests of a run label, each review and correction round once, listing each unit (runtime and kind) separately and marked incomplete when a part was partial or not reported. A worker's `usage` stays the session total over all its requests. No share of a plan limit (**Account quota**) is assigned to a request. _Avoid_: usage (the worker's total), bill.

**Measured** _(built December 11, 2026)_

The state of a **cost record** whose runtime closed the request with its final totals: the tokens are the provider's own counts. A dollar figure is never measured, only labeled.

**Partial** _(built December 11, 2026)_

The state of a **cost record** that holds counts but not the runtime's final totals, because the request was canceled, failed or interrupted, or still runs. The counts are a lower bound; a later count for the request's turn (Codex sends them late, with the turn ID) is added and a final one makes it measured.

**Not reported** _(built December 11, 2026)_

The state of a **cost record** when the runtime reported nothing for the request, and of a request stored by an older build or served by an older service. Never shown as 0.

**Copilot AI credits**

The spending unit the **Copilot CLI** reports. A nano-AIU is one billionth of a credit. The **cost record** stores the change in the session's counter for one request in nano-AIU, with its own exact, partial or unavailable state. Credit amounts have their own unit in cost totals.

**Copilot credit cap**

An optional soft limit on AI credits for each **Copilot CLI** session (minimum 30). A fresh session starts at zero, and the final model call may overshoot. The model sees the budget. When a worker reaches the cap, further requests for that worker fail before Copilot starts, including after a service restart.

**Account quota** _(built December 11, 2026; extended December 17, 2026)_

A plan limit or balance of an account a runtime or provider uses (Codex, Claude, Copilot, OpenCode Go, OpenRouter), as `account_quotas`, `quotas` and the TUI's Quotas view list it: the limit, how much is used or left (a share, or USD for OpenRouter), the reset time and when it was read. Every service writes what it reads to `plan-limits.json` in the state root, so the shared service and every session service show the same values. Codex limits come from an open Codex session (every 5 minutes) or, without recent ones, from a short `codex app-server` read; Claude limits from running Claude Code workers and the statusline reporter `quotas report-claude`; OpenCode Go and OpenRouter from their usage endpoints with a key from the macOS Keychain. A read that starts a process or asks a provider runs at most every 5 minutes per source over every service of the state root; otherwise the last values show with their age. Copilot shows used, entitled and remaining with the snapshot key and unit the Copilot CLI named, and never its login name; no key is ever shown. _Avoid_: credits (Copilot's own unit, and the OpenRouter balance is one value of the quota), usage (the tokens of a request).

**Heavy command** _(built December 10, 2026)_

A worker command that loads the machine for minutes: one in which any whitespace-separated token, also inside a quoted script (`bash -c 'cd app && xcodebuild test'`), is `xcodebuild` or `simctl` (`xcrun simctl …` included), and every **check** command. A wrapper that calls them (`make test`, `./scripts/test.sh`) is not recognized. At most `heavy_command_limit` of them (1 to 8, default 2, set in F9) run at a time on the whole machine, across the shared service and every session service of one state root: each running one holds a **heavy-command slot**, a file in `heavy-slots/` of the state root that its service locks, so a killed service frees its slots. A further one waits for a free slot; its worker shows the wait (`heavy_slot`), and the wait is neither model silence nor a stall. Codex commands inside the Codex sandbox are only counted: they occupy a place while their item runs but never wait.

**Restart (of a running request)**

Canceling a working or stalled request and handing its worktree, branch and partial work (as a WIP commit) to a new worker on another model, which continues the original task. The old request ends canceled with restarted_as; the new one carries restart_of. Different from the retry or model change of a failed request, which reruns it in the same worker.
