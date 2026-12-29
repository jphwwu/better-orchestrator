package main

var commandPages = map[string]commandHelp{
	"help": {
		usage:       []string{"help [COMMAND]"},
		description: "Print the command overview or the options and examples for a named command.",
		examples:    []string{"help", "help start"},
		guide:       gettingStarted,
	},
	"guide": {
		summary: "Preview, start or resume a run of named writers.",
		usage:   []string{"guide PLAN.json"},
		description: `Use a trusted JSON plan in a recognized conversation. Inspect the access,
checks and budget before typing start. Reopen the same file to resume.
Type bundle for full delivery details and ack to confirm receipt.
Approvals stay in the TUI. The guide never merges or pushes.`,
		examples: []string{"guide changes.json", "guide plans/release.json"},
		guide:    coordinatingHelp + "#guide-a-run",
	},
	"tui": {
		summary: "Open the supervision terminal.",
		usage:   []string{"tui [--session ID] [--repo PATH]"},
		description: `Open the interactive supervision terminal, where you can read worker
conversations, answer questions, and decide approvals. Running
better-orchestrator without arguments opens the same terminal.`,
		options: `View
  --session ID   Show one tab at a time, starting with this session.
                 Without this flag the conversation view spans sessions.
  --repo PATH    Limit the view to a Git checkout and its worktrees. Defaults
                 to BETTER_ORCHESTRATOR_REPO when set, or all repositories.`,
		examples: []string{"tui", "tui --session demo --repo ."},
		guide:    gettingStarted,
	},
	"demo": {
		summary: "Try the supervision terminal with sample workers.",
		usage:   []string{"demo"},
		description: `Open the supervision terminal with invented workers, repositories and
replies, so you can try the keys without an agent, a runtime or the shared
service. The demo reads and writes no state. Actions that would need the
service, such as sending a message or approving a request, only show a note.
When you are done, run tui to supervise your own workers.`,
		examples: []string{"demo", "tui"},
		guide:    gettingStarted,
	},
	"sessions": {
		summary: "List running sessions.",
		usage:   []string{"sessions"},
		description: `List sessions with local supervision sockets as JSON, including the shared
service when it is running. Use a session ID to open that session in the TUI.`,
		examples: []string{"sessions", "sessions && better-orchestrator tui --session demo"},
		guide:    gettingStarted,
	},
	"ps": {
		summary: "Show workers across sessions as a table.",
		usage:   []string{"ps [--repo PATH] [--mine] [--run LABEL]"},
		description: `Show one row per worker from the shared service and running private sessions.
SHORT ID shows eight characters after worker_. For your shared workers, run
better-orchestrator list in the same conversation and use the full workers[].id.
Check the name and repository if two workers share a short ID.

The table includes each worker's state and what needs attention. A request
that stalled reads "stalled", and a working request whose runtime was silent
past the silence threshold (2 minutes) adds "· silent 2 min". This command
reads the running sessions and can be used without starting the service.
An unavailable snapshot exits 1 with a warning on stderr. Rows from other
sessions still print. No services or no matching workers exits 0.
A completed request after a failure shows "completed". OLD counts unread
earlier failures. Check failed, error or skipped refers to the latest
request. Inspect its status for check details before accepting the result.

Under the table, one line "run LABEL: ..." gives the run sum of tokens and
cost for each run label of the listed workers: each root request with its
reviews and correction rounds, counted once. It reads "not reported" when
the service reports no cost, and "(incomplete ...)" when a part did not
report final counts.`,
		options: `View
  --repo PATH    Show workers for a Git checkout and its worktrees. A scoped
                 view hides idle workers from earlier runs. Defaults to
                 BETTER_ORCHESTRATOR_REPO when set, or all repositories.
  --mine         Show only the workers of this conversation, as list does.
                 Fails outside a recognized conversation, and hides private-
                 session workers, which have no owner.
  --run LABEL    Show the open workers, run cost and closed worker count for
                 this run label, including runs where every worker has closed.`,
		examples: []string{"ps", "ps --repo .", "ps --mine --run \"Release audit\""},
		guide:    gettingStarted,
	},
	"wait-worktree": {
		summary: "Wait for a writer's assigned checkout.",
		usage:   []string{"wait-worktree WORKER_ID"},
		description: `Wait for successful startup and verify the current Git checkout. Returns
worktree_path and branch as JSON. The writer may already be working.
Repeat this read after a lost response. Use wait REQUEST_ID for the reply.

Use the full worker_id from start or run better-orchestrator list in the same
conversation and copy the writer's workers[].id. The short ID from ps can
match several workers.`,
		examples: []string{"wait-worktree WORKER_ID", "wait-worktree WORKER_ID | jq -r .worktree_path"},
		guide:    coordinatingHelp,
	},
	"start": {
		summary: "Start a worker or preview its settings.",
		usage:   []string{"start --repo PATH (--task TEXT or --task-file PATH) [options]", "start --preview [options]"},
		description: `Start a worker for a task in a Git checkout and print its receipt as JSON.
A writing worker gets a dedicated worktree based on the checkout's committed
HEAD, or on the commit --base REF names. A read-only worker can review what
changed against any ref with --diff-base REF. Use the receipt's worker and
request IDs for follow-ups and results. A writer receipt records worktree_state
pending. Use wait-worktree WORKER_ID for its path and branch.`,
		options: `Task and worker
  --repo PATH        Git checkout. Required for a start.
  --task TEXT        Nonblank task. Choose this or --task-file.
  --task-file PATH   Read the task from a file (- for stdin).
  --profile NAME     Use a saved profile for omitted worker and review settings.
                     Explicit reviewer options replace the saved panel. Other
                     review options override the corresponding saved fields.
  --name NAME        Display name. Defaults to the checkout directory name.
  --kind KIND        Descriptive label. Defaults to the profile's kind
                     or no label.
  --run LABEL        Optional label shared by workers on the same run.
                     By default, the run label is empty.
  --keep-run-open    Writing workers with --run only. The service does not
                     archive the writers of this run of your conversation
                     automatically, so they take corrections until you close
                     them. Covers writers already open and later ones.
                     With the shared service, needs CODEX_THREAD_ID or
                     CLAUDE_CODE_SESSION_ID. Without the option, auto-close
                     applies.
  --conversation-label TEXT
                     Label of your conversation in the TUI, shared by all its
                     workers, old and new, until you set it again. Name the
                     topic of the work, not the directory. By default the
                     label is the directory name.
  --role ROLE        read-only or writing. Defaults to the profile's role
                     or read-only.
  --base REF         Git ref (branch, tag or SHA) a writing worker's worktree
                     starts from, resolved once at start. Defaults to the
                     checkout's HEAD. Fetch first: the service does not.
                     Not allowed for read-only workers. Not saved in profiles.
  --diff-base REF    Git ref (branch, tag or SHA) a read-only worker reviews the
                     checkout against. At start the service resolves REF and
                     the checkout's HEAD to commits and captures the diff from
                     their merge base to HEAD, the staged, unstaged and
                     untracked changes, the changed binary files and the log
                     of REF..HEAD as files in a directory the worker can read
                     (committed.patch, staged.patch, unstaged.patch,
                     commits.txt, changes.json). The task names the directory
                     and both commits, and status shows them under
                     diff_base. Same 8 MiB budget as the built-in review: past
                     it the worker starts with a note that the diff is
                     incomplete. The directory is removed when the worker
                     closes. Not allowed for writing workers, which use
                     --base. Not saved in profiles. The untracked files that
                     Git does not ignore are in the diff. Past the 8 MiB the
                     note names the largest directories and files with their
                     size; leave them out with --diff-paths.
  --diff-commit-files
                     With --diff-base, list changed paths under each commit
                     in commits.txt. Respects --diff-paths. Merges compare
                     with the first parent. The 1 MiB log limit includes the
                     paths. The task warns if the lists are incomplete.
  --diff-paths SPEC  Git pathspec that narrows the --diff-base diff, tracked
                     and untracked files alike. Repeat it: *.py includes,
                     ':(exclude)data' excludes, and exclusions alone leave
                     everything else in. Needs --diff-base. The preview and
                     status show the filter under diff_base.paths, and the
                     task names it. Kept when a worker is restarted. Not
                     saved in profiles.
  --commit MODE      auto or never. Writing workers only; defaults to the
                     profile's commit or auto. auto: the worker commits its
                     work on its branch, unless the task tells it not to.
                     never: the Git broker refuses git commit with a message
                     naming this option, the worker leaves its changes in the
                     worktree (staging still works) and you commit them from
                     the worktree. A commit message convention comes from the
                     profile's commit_convention; a ticket key goes into the
                     task. Not allowed for read-only workers. The preview
                     shows the resolved value.
  --project-only     Require verified project access for both roles (measured
                     Copilot CLI on macOS only). No user imports or approvals.
                     Name extra read paths explicitly. See --preview.
  --read-path DIR    Directory outside the checkout the worker may read but
                     never write, such as specs and tickets in another
                     repository. Repeat for more. For read-only and writing
                     workers of every runtime; a writer still writes only its
                     worktree. Resolved at start to an absolute directory
                     without symbolic links; the worker reads it live.
                     Refused, naming the rule: a path that does not exist or
                     is not a directory, the home directory, its parents and
                     /, the dot directories directly under the home directory
                     (~/.ssh, ~/.aws, ~/.config, ...) and everything in them,
                     ~/Library/Keychains and directories that contain it,
                     /System/Volumes, the service's state directory, the
                     temporary directories with the workers' runtime
                     directories, directories that contain the repository,
                     and directories with dangling links or links to
                     refused targets. An external target must resolve
                     outside home or into another read path named for
                     the worker, and must pass the same location rules.
                     Checked at start and whenever the runtime opens.
                     Defaults to the profile's read paths; --read-path ""
                     starts without them. OpenCode can read through a link
                     in a read path. Claude Code needs read permission on
                     its resolved target. OpenCode and Claude Code never
                     read ~/.ssh, ~/.aws, ~/.gnupg, ~/.config/gh, ~/.docker, ~/.kube,
                     ~/.netrc, ~/.git-credentials, ~/Library/Keychains
                     (Claude Code signs in through it) or the other
                     workers' worktrees and state, also through a link.
                     Codex reads every file, so the refusals do not limit
                     Codex.
  --mcp-server NAME  For Codex, enable only the named MCP servers: from
                     the Codex configuration, from a plugin, or codex_apps for
                     the ChatGPT connectors. Repeat for more. Omit to use the
                     profile's selection or the Codex defaults. Use
                     --mcp-server "" to disable every server. Preview shows
                     the selection. An unknown name is refused with the
                     available ones.
  --check COMMAND    Writing workers only. A shell command the service itself
                     runs, in order with the other --check commands, in the
                     worker's worktree after each of its requests completes
                     and before any review starts, for example --check "mvn -q
                     test-compile". Repeat for more, at most 8. It runs in the
                     host sandbox like the worker's own commands: no network,
                     writing only the worktree and the private directories,
                     the worker Git rules. Each command has 10 minutes
                     (BETTER_ORCHESTRATOR_CHECK_TIMEOUT) and the last 40 lines
                     of its output (at most 8 KiB) are kept. A check never
                     commits; its commands write only what they write, so
                     keep build output in ignored files. The first command
                     that exits non-zero or times out fails the check. With
                     --correction-rounds left the failure goes back to the
                     same writer as a correction (command, exit code, output)
                     and the review starts only after a passing check; with
                     none left, or without --correction-rounds, the request
                     ends with the failed check and review_outcome says the
                     review did not run. The result is the request's check in
                     status and wait. Defaults to the profile's checks;
                     --check replaces them, --no-check starts without them.
                     Not allowed for read-only workers.
  --no-check         Start without the profile's check commands.
  --required-case JSON
                     Fixed writer case with version, command, input and
                     expected strings. The service appends input as one
                     argument and checks stdout after dropping one final
                     newline. Repeat for more. At most eight commands
                     including --check. Changes require a new start.
  --env-file PATH    Writing workers only. An env file for a test database:
                     KEY=VALUE per line, # comments, no export, no quotes or
                     expansion, no multi-line value, at most 64 KiB. The
                     service reads it at each command it runs itself (the
                     check; for Claude Code and OpenCode also the host
                     sandbox runs) and sets its variables there; records keep
                     only the path. Output masks values of at least eight
                     bytes and shorter credentials as whole words.
                     Refused, naming the rule: the home directory,
                     anything below a dot entry of it (~/.config, ~/.zshrc),
                     the secret stores and files linked into them, the
                     service state and the worktrees, files not owned by you
                     or writable by group or other, and keys such as PATH,
                     DYLD_*, LD_*, GIT_*, *_OPTIONS, *_OPTS, MAVEN_ARGS,
                     CLASSPATH and every variable the host sandbox sets.
                     Claude Code and OpenCode workers cannot read the file;
                     Codex workers can. Commands in a runtime's own sandbox
                     and Codex's own commands get no variables. Defaults to
                     the profile's; --env-file "" starts without it.
  --allow-localhost PORT
                     Writing workers only. TCP port on localhost (1 to 65535)
                     the same commands may connect to, for example 5432.
                     Repeat for more. The network stays closed otherwise.
                     Seatbelt's localhost also covers the Mac's own interface
                     addresses on these ports; an open port can be a way out
                     (a local proxy, a Docker API over TCP). Defaults to the
                     profile's; --allow-localhost "" starts without them.
  --github-read OWNER/REPO
                     Give the worker read access to issues, pull requests and
                     project items in this GitHub repository. Repeat to name
                     more repositories. An empty value clears the profile list.
  --simulator-tests  Codex writing workers only. The worker gets the tool
                     worktree_simulator_test: the service runs the xcodebuild
                     test commands .better-orchestrator/simulator-tests in the
                     worktree's base commit lists, on a simulator, in its host
                     sandbox for simulator tests (no network, writes only in
                     the worktree and private directories), after a heavy-
                     command slot is free. The list needs no confirmation; the
                     worker's own edit of it changes nothing. Processes the
                     simulator starts run outside every sandbox. Defaults to
                     the profile's; --simulator-tests=false starts without it.
  --runtime RUNTIME  codex, opencode, claude-code or copilot. Defaults to the profile's
                     runtime or codex. Copilot CLI requires copilot login.
                     Measured with 1.0.125 on macOS; later 1.0 patches are
                     accepted. A refused installation or version is named
                     by path. Its worker commands have
                     no network or localhost access for database tests.
  --model NAME       Codex family (preferred) or exact ID. Use provider/model
                     for OpenCode. Claude Code uses its configured model.
                     Omit to use the profile or runtime default.
  --effort LEVEL     Codex accepts low, medium, high, xhigh, max, or ultra,
                     subject to model support. OpenCode uses model-supported
                     levels. Claude Code uses its configured effort. Omit to
                     use the profile or runtime default.

Launch
  --no-questions     Have the worker proceed on its own and report assumptions.
  --run-budget ID,LIMIT_NANO_AIU,RESERVE_NANO_AIU
                     Reserve per paid start under a conversation's run ID.
                     Requires --submission-id. In-flight calls can overshoot.
  --max-credits N    Copilot CLI only. Set a soft
                     cap per session, minimum 30. A fresh session starts
                     at zero. The last call may overshoot. The model sees
                     the budget and may cut its task short. A worker that
                     reaches the cap takes no further requests. Without the
                     flag or a profile setting, there is no cap.
  --max-steps N      Read-only workers only. After N steps (tool calls) of a
                     request, the service asks the worker once, through send
                     now, to answer with its result so far. Only Codex is
                     asked: the other runtimes might run the message as a
                     turn of their own, and one that cannot take a message
                     mid-turn cannot be asked at all; the request shows a
                     notice instead. Nothing is canceled and no turn is
                     added. The request's step_limit shows what happened
                     (status, wait; reply and wait --reply on stderr).
  --stall-after DURATION
                     Stall limit, such as 15m: a request whose runtime sends
                     nothing this long, with no command running and nothing
                     waiting for the user, is shown as stalled and wakes
                     wait and wait --any. 0 turns stalls off. Defaults to the
                     profile's limit or the service's (10 minutes, or
                     BETTER_ORCHESTRATOR_STALL_LIMIT). Nothing is canceled.
  --no-review        Skip the profile's review and correction rounds for this start.
  --ask-approvals    Allow a writing worker to ask the user for approvals.
                     Approvals are disabled by default. OpenCode and Claude
                     Code writers run reads and other foreground commands,
                     also joined with && ; || | (OpenCode also with a
                     timeout), in the host sandbox without asking; they ask
                     for network, simulator, background commands and
                     sandbox denials. Allow for this worker covers one
                     command joined only with reads; otherwise the review
                     says why not.
  --preview          Print resolved settings without starting a worker. Repo
                     and task are optional in preview mode. Off by default.
  --submission-id ID
                     Optional unique ID. Retry the same submission with this
                     ID to get the original receipt.` + copilotConfigurationOptions,
		examples: []string{
			`start --repo . --role read-only --diff-base origin/main --task "Review the changes"`,
			`start --repo . --role writing --base origin/main --task "Fix the parser" --reviewer-runtime codex`,
			`start --repo . --role writing --task "Fix the parser" --check "mvn -q test-compile" --reviewer-runtime codex --correction-rounds 3`,
		},
		examplesFirst: true,
		guide:         coordinatingHelp,
		review:        true,
	},
	"models": {
		summary: "List the models of a runtime or check one over ACP.",
		usage: []string{"models --runtime opencode [--provider NAME] [--json]", "models --runtime opencode --check PROVIDER/MODEL [--json]",
			"models --runtime codex|claude-code|copilot [--json]"},
		description: `List the models of a runtime (OpenCode, Codex, Claude Code or Copilot), or check
one OpenCode model the way an OpenCode worker's start does. With --runtime opencode
it lists one provider/model name per line. That list comes from
opencode models, run in the read-only worker sandbox with the credentials a
worker would use, so it shows what a worker can choose. Names are enough to
start a worker with --model; the list shows no effort variants or context
sizes. The check opens an ACP session in an empty folder, selects the model,
prints the effort variants OpenCode offers for it and the one it starts on,
and deletes the session. It sends no prompt, so it costs no provider request.
A model OpenCode rejects is an error with exit status 1 that carries
OpenCode's message. A model that passes can still be refused by its provider
at the first prompt; the worker then fails with "the provider rejected model".
The opencode forms talk to OpenCode directly and start no service.

For --runtime codex, claude-code or copilot the shared service answers from the same
source as the MCP tool list_models, and starts if it is not running. Codex
lists its models with their efforts and default effort from its App Server
(model/list). Claude Code has no catalog: the output says it accepts the
aliases and model IDs Claude Code accepts, gives the default model from its
settings, and says that efforts are not supported by this backend. Copilot
CLI lists its model IDs over ACP without sending a prompt. A runtime
that is not signed in, or does not answer within 20 seconds, is an error with
the reason. The service caches a list for 5 minutes. Against an older service
the command says to update the service.`,
		options: `Runtime
  --runtime RUNTIME  Required: opencode, codex, claude-code or copilot.

List
  --provider NAME    Keep only the models of this provider, such as
                     github-copilot. An unknown provider is an error that
                     names the providers OpenCode lists. Off by default.

Check
  --check MODEL      Check this provider/model over ACP and print its effort
                     variants. Cannot be combined with --provider.

Output
  --json             Print one JSON object: models for a list, or model,
                     efforts and default_effort for a check. For codex, claude-code
                     and copilot, the service's answer for the runtime. By
                     default, print plain text.`,
		examples: []string{
			"models --runtime opencode --provider github-copilot",
			"models --runtime opencode --check github-copilot/gpt-5.6-luna",
			"models --runtime copilot",
		},
		guide: coordinatingHelp,
	},
	"capabilities": {
		summary: "Show what each runtime offers each role.",
		usage:   []string{"capabilities [--runtime RUNTIME] [--role ROLE]"},
		description: `Print, as JSON, what each runtime (codex, opencode, claude-code, copilot) offers each
role (read-only, writing) before you start a worker: Send now, Interrupt & send,
a cancel that keeps the session, questions, approvals, simulator tests, a test
database, network, MCP servers and skills. Each is supported, unsupported or
unknown, with a reason where it is not a plain yes. unknown with "known after
the first request" is a value only an open session knows. The output also
carries the installed version of each runtime and whether it is signed in.
mcp_servers describes selection with start --mcp-server and is supported
for Codex workers.

The shared service answers, from the same description the start validators and
the send_now_unavailable and interrupt_unavailable flags of list use, so they
agree with it. The answer is the MCP tool runtime_capabilities. The version
comes from the runtime's --version; no runtime session starts. The service
starts if it is not running. Against an older service the command says to
update the service.`,
		options: `Filters
  --runtime RUNTIME  Describe only codex, opencode, claude-code or copilot. By default
                     all four.
  --role ROLE        Describe only read-only or writing. By default both.`,
		examples: []string{
			"capabilities",
			"capabilities --runtime opencode --role writing",
			"capabilities | jq '.runtimes[] | {runtime, signed_in}'",
		},
		guide: coordinatingHelp,
	},
	"quotas": {
		summary: "Show how much of each plan is left.",
		usage:   []string{"quotas [--table]", "quotas report-claude < statusline.json", "quotas set-key <opencode-go|openrouter>", "quotas remove-key <opencode-go|openrouter>"},
		description: `Print the plan limits and balances of every account, before a long run: as
JSON (the MCP tool account_quotas), or with --table as a table for people with
one line per window or balance: what is left, the reset in local time, the age
of the value and its status (available, stale or no-data) with the reason.

Sources: codex (the plan windows, further pots of rateLimitsByLimitId, credits
and the individual limit), claude-code (five_hour, seven_day and spend_limit),
copilot (used, entitled and remaining with the snapshot key and unit the
Copilot CLI names; unverified for paid plans), opencode-go (the 5h, weekly and
monthly meters), openrouter (the account's credits and the key's limit in
USD) and the optional local reporter file opencode-quota.json. A source with
nothing to show is no-data and says why, for example that no key is set up;
old values are stale and show their read time.

Reads: an open Codex session is asked every 5 minutes. Without one, quotas
starts codex app-server for one account/rateLimits/read without a thread and
ends it, at most every 5 minutes over every service of the state root. The
Copilot CLI, OpenCode Go and OpenRouter are asked at most every 5 minutes as
well. The keys of OpenCode Go and OpenRouter come from the macOS Keychain
(generic passwords better-orchestrator-opencode-go and
better-orchestrator-openrouter). Claude limits come from running Claude Code
workers and from report-claude.

set-key stores a provider's API key in the Keychain from this binary, so only
it reads the key without a prompt. It reads the key from standard input only:
in a terminal it asks and reads without echo, otherwise it reads the whole
input, which must be one line. remove-key deletes it. Neither prints the key
or needs the service.

report-claude reads the JSON Claude Code passes to a statusline command on
standard input and writes only its rate_limits, with the time, to
plan-limits.json. It needs no running service, prints nothing, writes at most
once a minute and always exits 0. In a statusline script that reads its input
with input=$(cat), add this line after that one:
  printf '%s' "$input" | better-orchestrator quotas report-claude

The services of one state root share what they read through plan-limits.json.
Privacy: the answer names the plan type and usage of every account to whichever
model coordinates; the Copilot login name and the keys are never shown. The
service starts if it is not running. Against an older service the command says
to update the service.`,
		options: `Output
  --table            Print a table for people instead of JSON.`,
		examples: []string{
			"quotas --table",
			"quotas set-key openrouter",
			"quotas | jq '.sources[] | {source, status, reason}'",
		},
		guide: coordinatingHelp,
	},
	"profile": {
		summary: "Manage saved worker settings.",
		usage:   []string{"profile list | show NAME | remove NAME", "profile save NAME [options]", "profile edit NAME [options]"},
		description: `List, inspect, create, update, or remove user-local worker profiles. Names
have 1 to 64 ASCII letters, digits, hyphens, or underscores and start with
a letter or digit. On save, omitted settings use the built-in defaults when
you start a worker. On edit, omitted settings keep their saved values. Pass
an empty string to clear a worker setting. Review settings apply to writing
requests. Use show or start --preview to see the review block.`,
		options: `Settings for save and edit
  --runtime RUNTIME  codex, opencode, claude-code or copilot. The start default
                     is codex. See start --help for the Copilot CLI limits.
  --role ROLE        read-only or writing. The start default is read-only.
  --kind KIND        Descriptive label. Defaults to no label.
  --model NAME       Codex family such as astra (preferred) or exact ID.
                     OpenCode requires provider/model. Omit to use the runtime's
                     configured model.
  --effort LEVEL     Codex accepts low, medium, high, xhigh, max, or ultra,
                     subject to model support. OpenCode uses model-supported
                     levels. Omit to use the runtime's configured effort.
                     Claude Code uses its own model and effort settings.
  --commit MODE      auto or never: the default commit option of a writing
                     worker started with this profile. Empty clears it. An
                     explicit start --commit wins. A start that makes the
                     worker read-only ignores it.
  --commit-convention TEXT
                     Free text, for example "Conventional Commits, ticket key
                     in the footer". Better Orchestrator adds it to the charter
                     of a writer that commits (commit auto), not under never.
                     The ticket key changes per task: put it into the task.
                     Empty clears it. Shown by profile show.
  --read-path DIR    Directory outside the checkout the worker may read but
                     never write. Repeat for more; the list replaces the saved
                     one, and an empty string clears it. Must be absolute
                     after the command resolves it; the refusal rules of
                     start --read-path apply when a worker starts.
  --mcp-server NAME  Repeat to select more servers. Replaces the saved MCP
                     server selection. Use --mcp-server "" to save a
                     selection with no servers. An explicit selection on
                     start overrides the profile.
  --check COMMAND    Check command of the profile's writing workers, run after
                     each request completes and before any review (see start
                     --check). Repeat for more; the list replaces the saved
                     one. A start with --check replaces it, --no-check starts
                     without it. Not allowed with the read-only role.
  --no-check         Clear the saved check commands.
  --env-file PATH    Env file of the profile's writing workers (see start
                     --env-file); an empty string clears it. The path rules
                     apply when a worker starts.
  --allow-localhost PORT
                     Localhost port of the profile's writing workers (see
                     start --allow-localhost). Repeat for more; the list
                     replaces the saved one, an empty string clears it.
  --github-read OWNER/REPO
                     Grant GitHub reads to workers started with this profile.
                     Repeat for more repositories. An empty value clears it.
  --simulator-tests  Give the profile's Codex writing workers the simulator
                     test tool (see start --simulator-tests). Use
                     --simulator-tests=false to clear it.
  --no-questions     Set the default for new workers using this profile.
                     Use --no-questions=false to clear it.
  --max-credits N    Copilot CLI only. Set the soft
                     cap for each session (see start --max-credits).
                     Edit with --max-credits -1 to clear it.
  --stall-after DURATION
                     Stall limit of the profile's workers, such as 15m; 0
                     turns stalls off, default removes the setting.
  --no-review        Edit only. Remove the entire saved review block.` + copilotConfigurationOptions,
		examples: []string{
			"profile save implementer-reviewed --role writing --runtime codex --reviewer-runtime codex --reviewer-effort high --correction-rounds 100",
			"profile edit implementer-reviewed --correction-rounds 3",
			"profile edit implementer-reviewed --no-review",
		},
		guide:  coordinatingHelp,
		review: true,
	},
	"submit": {
		summary: "Send a follow-up to a worker or a run.",
		usage:   []string{"submit WORKER_ID (--task TEXT or --task-file PATH) [options]", "submit --worker WORKER_ID (--task TEXT or --task-file PATH) [options]", "submit --run LABEL (--task TEXT or --task-file PATH) [options]"},
		description: `Send a task to an existing worker and print its receipt as JSON. If the
worker is busy, the request queues. Use the request ID to check progress or
wait for the reply.

With --run the JSON lists the open workers' receipts or refusals, any earlier
receipts for workers that have closed, and the number of closed workers.
It exits with status 1 on a worker refusal or if the run has no open workers
and no earlier receipt.

With --interrupt the message does not wait: the running request stops, and the
message starts at once, ahead of the messages already queued, which stay queued.
The stopped request ends canceled; its canceled_by action is interrupt, and its
interrupted_by names the new request. The receipt names it in
interrupted_request_id. No WIP commit is made: a writer's partial changes stay
uncommitted in its worktree, and the same worker continues, in the same runtime
session where the stop keeps it. The stopped request gets no check and no
review; both run after the new request, as for any request. When the stop ends
the runtime session (the request was stalled, or the runtime did not answer the
stop) and the next session does not resume it (Codex and Claude Code never do),
the new request starts in a new session with only excerpts and carries
context_loss: in the
receipt when that is known in advance, else in its status. resend_request_id
names the stopped request; the service does not send its task again, so resend
it yourself if the work should go on. On an idle worker --interrupt is a normal
submit: it starts at once, or after a stop that is already under way, behind any
message that was sent with --interrupt before it.
It is refused for a worker of another conversation (the user may interrupt any
worker in the TUI), and for a worker whose runtime ended its session at an
earlier cancel (an OpenCode that does not keep it, which interrupt_unavailable
names): queue the message or cancel the request first.

With --now the message goes into the running turn, which goes on: the runtime
reads it at its next step, as "send now" in the Codex and Claude Code apps does.
No request is recorded for it. The receipt names the running request and says
sent_into_running_request; that request's steps show the message, its sent_now
lists it, and its review checks the changes against the task and this message.
Queued messages stay queued behind the running request. On an idle worker --now
is a normal submit. It is refused, and nothing is sent, for a worker of another
conversation, while the running request is being stopped, while it has no turn
that takes messages (before its turn starts, or during its check and review),
and for a runtime that cannot take a message mid-turn (a Claude Code read-only
worker without dependency caches, an OpenCode without ACP steering): use
--interrupt or queue the message. The message counts as sent once the runtime
confirmed it; without that confirmation within 10 seconds the outcome is
unknown, nothing is recorded, and status shows whether the turn took it.`,
		options: `Request
  --worker WORKER_ID
                     Alternative to the positional worker ID. Use the full ID
                     from a receipt or list.
  --run LABEL        Follow up with your workers carrying this run label.
                     Excludes a worker ID. Reviewers and verifiers are excluded.
  --task TEXT        Nonblank task or follow-up. Choose this or --task-file.
  --task-file PATH   Read the task from a file (- for stdin).
  --interrupt        Stop the worker's running request and start this message
                     at once. Off by default: the message queues.
  --now              Send this message into the worker's running turn, which
                     goes on. Excludes --interrupt.
  --profile NAME     Apply saved review settings to this request. A Codex
                     profile also supplies model and effort defaults to a
                     Codex worker. The receipt lists mismatched runtime,
                     role, kind and unused model settings as ignored.
                     Each follow-up selects its own review settings.
  --no-review        Skip the profile's review for this request. Incompatible
                     with explicit reviewer options.
  --submission-id ID
                     Optional unique ID. Retry the same submission with this
                     ID to get the original receipt for each accepting worker.

Model settings
  --model NAME       Optional Codex family (preferred) or exact ID to apply
                     when this request starts. By default, keep the worker's
                     model.
  --effort LEVEL     Optional reasoning effort supported by the selected Codex
                     model. If omitted, keep the current effort when the model
                     stays the same and still supports it. Switching models
                     without this option uses the new model's default effort.
  OpenCode and Claude Code accept only the worker's existing model and effort.`,
		examples: []string{
			`submit WORKER_ID --task "Fix the edge case" --profile implementer-reviewed --no-review`,
			`submit --worker WORKER_ID --task "Fix the edge case" --reviewer-runtime codex --correction-rounds 3`,
			`submit --worker WORKER_ID --task "Finish the migration" --reviewer-runtime codex --correction-rounds 100`,
		},
		guide:  coordinatingHelp,
		review: true,
	},
	"answer": {
		summary: "Answer a pending worker question.",
		usage:   []string{"answer REQUEST_ID [--question ID] --text TEXT", "answer REQUEST_ID [--question ID] --answer PROMPT_ID=VALUE [...]"},
		description: `Answer a question on a worker of your conversation or an unowned worker.
Use status to find prompt IDs and choices. Secret questions stay in the TUI.`,
		options: `  --question ID             Required when several questions are pending.
  --text TEXT               Answer a question with exactly one prompt.
  --answer PROMPT_ID=VALUE  Supply an option label, value or free text.
                            Repeat for each prompt or multiple selection.`,
		examples: []string{"answer REQUEST_ID --text 'Use SQLite.'", "answer REQUEST_ID --question QUESTION_ID --answer format=JSON --answer tests=unit"},
		guide:    coordinatingHelp,
	},
	"ack": {
		summary: "Confirm a wait result or bundle without waiting again.",
		usage:   []string{"ack ACK_ID"},
		description: `Pass the ack_id or bundle_id from a wait after processing its events.
The command returns the ID as JSON and works after the last worker closes.
Only the current owner can confirm a finished result. A repeated confirmation
is safe for seven days. An unknown ID or another conversation's ID fails.
You can also pass the ID to your next wait with --ack.`,
		examples: []string{"ack ACK_ID", "ack BUNDLE_ID"},
		guide:    coordinatingHelp,
	},
	"wait": {
		summary: "Wait for a request or any undelivered results.",
		usage: []string{"wait REQUEST_ID [REQUEST_ID ...] [--tool-groups] [--full] [--timeout SECONDS] [--stall DURATION] [--ack ID]",
			"wait REQUEST_ID --reply [--timeout SECONDS] [--stall DURATION] [--ack ID]", "wait --any [--tool-groups] [--full] [--debounce SECONDS] [--ack ID]",
			"wait --run LABEL [--brief] [--until-quiescent] [--timeout SECONDS] [--debounce SECONDS] [--ack ID]"},
		description: `Wait for a shared-service request to finish, ask a question or stall. A JSON
result with "awaiting_answer": true includes the pending questions you have
not confirmed. A request whose runtime stays silent longer than its stall
limit (10 minutes unless the worker was started with another) returns with
"status": "working" and a "stalled" object (since, seconds, limit_seconds),
and the command exits with code 3. The worker keeps running: wait again,
cancel it, send a follow-up or restart it with another model. A JSON wait returns
an ack_id for your pending results, questions and stalls. After processing
them, run ack ACK_ID or pass --ack ID on your next wait. Without confirmation,
questions and stalls return while pending. A finished request remains readable
by ID. Deduplicate results by request_id across waits and bundles.
With several request IDs the first of them to finish, ask or stall is
returned, and "also_stalled" lists the other given requests that are stalled
then (request_id, worker_id, since, seconds, limit_seconds); the ack_id covers
them too, and the field is absent without other stalls.
With --reply a stall prints nothing on stdout, one line on stderr (since when,
the silence, the limit, what to do next and the --ack ID) and exits with code
3.

wait --any returns a delivery bundle: the conversation's finished requests,
questions and stalls not yet confirmed. The first line is "bundle: ID", then
one JSON object per result, each with "bundle_id" and, when the bundle was
sent before, "repeat": true. Pass the ID with --ack on your next wait --any:
it confirms the bundle and then waits for the next one. You can also use
ack ID. Until then the bundle keeps its ID and all finished entries. A
targeted ack can remove questions and stalls from the replay. Automatic
archival of a read-only worker requires confirmation or a user read of
its last result. Finished requests that end
within the debounce (20 seconds by default) of the first come in one bundle.

wait --run LABEL waits for one run of this conversation's workers and prints
"bundle: ID" and then one JSON object: "entries" (one compact entry per
request: status, a reply excerpt with "reply_truncated", check and review
verdict, questions, stall, a one-line "cost" summary; a reviewer's request inside its writer's entry
under "reviews", or later as an entry with "update_of"), "woke_for"
(question, stall, rate_limit, failure, event, quiescent, timeout or repeat),
"quiescent", "more" (the rest comes with the next wait, without debounce)
and, when the run is still working, "busy" naming each worker and why. Pass
the ID with --ack as with wait --any. A return without entries has no bundle
line and needs no ack. Without --until-quiescent a quiescent run is no event:
the wait blocks until one comes or --timeout ends. With --until-quiescent a
timeout returns what finished
so far with "woke_for": "timeout"; a confirmed stall or an unanswered
question keeps the run busy until it ends.
The default JSON includes summaries of steps and prior review rounds and the
first 500 characters of the task ("task_truncated": true when it was longer).
Only the current owner receives a result ack_id. A text read (--reply) or
the status read after a targeted timeout issues no result ack_id, even if
the request has just finished. An explicit --ack can still take effect.
Older services require an update before any wait.
With --timeout, a request that is still running when the time is up is not an
error: the JSON is its current status with "wait_timed_out": true, and the
worker keeps running. Wait again later for the reply.`,
		options: `Result
  --timeout SECONDS
                 Stop waiting after SECONDS for named requests or --run.
                 For a bounded bundle wait use --run LABEL, not --any.
                 With --reply, questions do not wake the wait. On timeout
                 it fails and names pending questions or approvals.
                 Without --reply, a question wakes a targeted wait.
  --stall DURATION
                 Return a request once its runtime was silent for DURATION,
                 such as 5m, instead of its stall limit; 0 waits without
                 stall returns. Also works with --reply.
  --reply        Print the reply alone for one request. Fails if the request
                 did not complete successfully with a reply. A stall exits
                 with code 3 and one line on stderr. Off by default.
  --tool-groups  Include full tool groups with output and complete review
                 history in the JSON result.
  --full         Include the whole task text, not its first 500 characters.
  --any          Wait for a delivery bundle of the current recognized
                 conversation: undelivered results, unconfirmed questions and
                 stalls (marked "stalled") of its workers. By default, wait
                 for the named IDs.
  --ack ID       Confirm the bundle or wait result with this ID first, then
                 wait. An ID this conversation confirmed before is a no-op;
                 one it was never given is refused and confirms nothing.
  --debounce SECONDS
                 With --any or --run, hold finished requests SECONDS after
                 the first of them ended, so close ones come in one bundle.
                 Default 20; 0 returns on the first. Questions, stalls, rate
                 limits and failures are never held.

Run
  --run LABEL    Wait for the workers of this conversation with the run
                 label LABEL, with their reviewers and verifiers, and print
                 the run's delivery bundle as one JSON object of compact
                 entries. A label with no worker of this conversation is
                 refused. Against an older service the command says to
                 update the service.
  --brief        With --run, print the optional bundle ID, then woke_for,
                 more, repeat and busy on one line on stdout, followed
                 by one line per entry. Use
                 status REQUEST_ID for the full reply.
  --until-quiescent
                 With --run, return only once the run is quiescent: no
                 running request, review, verifier or correction round, no
                 correction hold and no queued follow-up. A question, stall,
                 rate limit or failure still returns at once. --timeout
                 defaults to 1800 here; 0 waits without a limit.`,
		examples: []string{"wait REQUEST_ID OTHER_ID --stall 5m", "wait --any --ack bundle_7kq2mzx4wd3n", "wait --run nightly --until-quiescent --ack bundle_7kq2mzx4wd3n"},
		guide:    coordinatingHelp,
	},
	"list": {
		summary: "List this conversation's workers in the shared service.",
		usage:   []string{"list [--all] [--closed [--run LABEL] | --costs | --adopted-change IDS ...]"},
		description: `List shared-service workers as JSON with their full worker IDs, states,
settings, pending question summaries and the owning conversation label. Use these IDs for
commands that address a worker.

  --all          List the workers of every conversation. By default, list
                 only those of the current recognized conversation. Without
                 a recognized conversation, list every worker.
  --closed       List the 50 newest closed workers with their names, run labels,
                 request IDs, latest request status and recorded close time.
                 The omitted field counts additional matches.
  --run LABEL    With --closed, list only workers of this run.
  --costs        Reconcile full runs, separating aborted and unassigned work.
  --adopted-change IDS
                 Report the costs of one manually adopted writer request.
                 Give its ID, then optional comma-separated request IDs for
                 other attempts. Includes reviews and correction rounds.
                 Repeat for further changes. Implies --costs.`,
		examples: []string{"list", "list --closed --run \"Release audit\"", "list | jq '.workers[].id'"},
		guide:    coordinatingHelp,
	},
	"reply": {
		summary: "Print an available reply without waiting.",
		usage:   []string{"reply REQUEST_ID"},
		description: `Print the reply of a finished request, as wait --reply does. A failed
or skipped check or a check that could not run adds a notice to the reply.
A canceled or interrupted request's partial reply is marked incomplete
and the command exits with status 1.
If the request is still running, the command exits immediately and reports
pending questions or approvals when the service supplies them.
Reading text leaves delivery pending. Use a JSON wait to get an ack_id.`,
		examples: []string{"reply REQUEST_ID", "reply REQUEST_ID > reply.txt"},
		guide:    coordinatingHelp,
	},
	"status": {
		summary: "Check a request without waiting.",
		usage:   []string{"status REQUEST_ID [--tool-groups] [--full]"},
		description: `Read a shared-service request's current state and available results as JSON.
The default JSON includes summaries of steps and prior review rounds and the
first 500 characters of the task ("task_truncated": true when it was longer).
Use the request ID from its receipt. This read never confirms a result
or issues an ack_id.

mcp_servers shows an explicit selection of server names.
An empty list means no servers are enabled.

A canceled or failed writer request shows wip_commit, the commit "WIP: <worker
name> (canceled)" or "(failed)" that saved its partial changes, or wip_message
with the reason there is none (--commit never, a merge in progress, a process
of the worker that could not be confirmed ended). A failed request's error
names the denied operation when OpenCode stopped after one.

cost is the request's own tokens and cost record, with state measured,
partial or not_reported (never 0). A Claude Code request shows its
total_cost_usd as api_price_equivalent_usd next to billing (subscription or
api_key): the tokens at API list prices, not a bill. OpenCode's own figure is
runtime_cost_usd, shown as "$x estimated by OpenCode"; the state (measured,
partial) belongs to the tokens. review_outcome is absent for a read-only
worker and reads "not requested" for a writer without a reviewer. cost_total
sums the request with its reviews, verifiers and correction rounds. usage stays the worker's total over all its
requests.

mcp_server_statuses shows the reported state of each Copilot MCP server.`,
		options: `Output
  --tool-groups  Include full tool groups with output and complete review
                 history in the JSON result.
  --full         Include the whole task text, not its first 500 characters.`,
		examples: []string{"status REQUEST_ID", "status REQUEST_ID --tool-groups", "status REQUEST_ID --full"},
		guide:    coordinatingHelp,
	},
	"changes": {
		summary: "Inspect worktree changes and evidence.",
		usage:   []string{"changes REQUEST_ID [--patch]"},
		description: `Inspect changes, test evidence, and reviews for a finished writing request.
The JSON result identifies committed, staged, unstaged, and untracked paths
and shows how evidence matches the current worktree. Read acceptance.execution_scope,
acceptance.blockers and acceptance.next_action before taking a change. Local checks
may use ignored files. Only required cases run in fresh checkouts. A completed
request can still have a failed check or an unverified review.`,
		options: `Output
  --patch        Include bounded patches for committed, staged, and unstaged
                 changes. By default, omit patch text.`,
		examples: []string{"changes REQUEST_ID", "changes REQUEST_ID --patch"},
		guide:    coordinatingHelp,
	},
	"joint-check": {
		summary: "Run selected writers' checks on a disposable joint checkout.",
		usage:   []string{"joint-check [--repo PATH] [review options] WORKER_ID WORKER_ID [WORKER_ID ...]"},
		description: `Select finished writers from list in the order to combine them. Each needs
current acceptance evidence. At least one needs an exact independent review
of its writer revision. The checked-out branch must match the writers' base.
The CLI checks an isolated combination in the host sandbox. To request a
separate review, specify a submission ID and runtime. The shared service
then runs the same check and reviews the combined patch only on success.
Use the same ID without reviewer options to refresh the checks and read
the review without another start. Only ready_for_decision supports a manual
decision. A blocker exits nonzero. Read blocker and next_action for the
missing evidence or operational issue. A missing individual review names
a current writer request to review explicitly. No merge, push or acknowledgment occurs.`,
		options: `Target
  --repo PATH             Clean source checkout (default: current directory).
Review
  --submission-id NAME    Inspect or request a combined review by name.
  --reviewer-runtime R    Request one paid review with this runtime.
  --reviewer-model NAME   Model for that reviewer.
  --reviewer-effort LEVEL Reasoning effort for that reviewer.`,
		examples: []string{"joint-check worker_first worker_second", "joint-check --submission-id pair --reviewer-runtime codex worker_first worker_second", "joint-check --submission-id pair worker_first worker_second"},
		guide:    coordinatingHelp,
	},
	"diagnose": {
		summary: "Analyse a stalled, canceled or failed request.",
		usage:   []string{"diagnose REQUEST_ID"},
		description: `Analyse one request afterwards, for example a stall, with one command. The JSON
result holds the request's timeline from the service's records (steps with kind,
title, status and time, never their output; cancel, restart, stall), the lines
the service logged for it, and the path of the runtime's own record of the
conversation: an OpenCode session export, which the service keeps in
runtime-records in its state directory when a request is canceled, restarted or
fails and removes after 7 days or, oldest first, above 1 GB in all; or a Claude
Code transcript. For Codex it says there is no runtime record.

OpenCode exports keep the HTTP status and filtered provider errors. Copilot
CLI exports can contain prompts and tool output. Keep transcripts, exports,
logs and pending approval screens private. Review the report before sharing
it, including command titles, paths and older history.`,
		examples: []string{"diagnose REQUEST_ID", "diagnose REQUEST_ID | jq .session_record"},
		guide:    coordinatingHelp,
	},
	"github-pr": {
		summary: "Inspect a writing worker's pull request.",
		usage:   []string{"github-pr WORKER_ID [--pr PR] [--refresh]"},
		description: `Inspect GitHub pull request status for a writing worker, including available
checks and review findings. The result also shows whether the local HEAD
matches the observed pull request head.`,
		options: `Pull request
  --pr PR        Select a positive pull request number, OWNER/REPO#NUMBER, or
                 GitHub pull request URL. Omit for unique automatic matching.
  --refresh      Query GitHub now. By default, read the service's last
                 observation if available.`,
		examples: []string{"github-pr WORKER_ID", "github-pr WORKER_ID --pr 42 --refresh"},
		guide:    coordinatingHelp,
	},
	"review": {
		summary: "Review the current changes for a finished writing request.",
		usage:   []string{"review REQUEST_ID [options]"},
		description: `Run an independent read-only review of the current worktree for a finished
writing request. The writer must be idle and the worktree must have changes.
The receipt identifies the first reviewer. Inspect the writer request for
the whole panel and correction progress.`,
		options: `Submission
  --submission-id ID Recover the same review receipt on retry. Required for
                     budgeted writers. Use a new ID for a fresh review.

Profile
  --profile NAME     Use saved review settings. Explicit review flags override
                     the corresponding saved settings.

Correction eligibility
  Only the current owner can authorize corrections on the latest request of
  an open writer. Use a new writing request if it already belongs to a loop.`,
		examples: []string{
			"review REQUEST_ID --profile implementer-reviewed",
			"review REQUEST_ID --reviewer-runtime codex --correction-rounds 3",
			"review REQUEST_ID --reviewer-runtime codex --correction-rounds 100",
		},
		guide:  coordinatingHelp,
		review: true,
	},
	"dismiss": {
		summary: "Dismiss one independent review finding.",
		usage:   []string{"dismiss REQUEST_ID FINDING_ID --reason TEXT"},
		description: `Dismiss a finding of the current independent review before a correction
round sends it, for example when a later instruction or answer changed the
requirement. REQUEST_ID is the writing request or one of its reviewers or its
verifier. Take FINDING_ID from the review's findings in status. A correction
round sends only findings that are not dismissed; when none are left, the loop
stops with the reason dismissed. Only workers of your conversation and
unowned workers are accepted. Dismissing is refused once the correction round
for that review started. The dismissal stays visible in the review with its
reason and source.`,
		options: `  --reason TEXT  Why the finding does not apply. Required.`,
		examples: []string{
			"dismiss REQUEST_ID REVIEWER_REQUEST_ID-1 --reason 'The follow-up asked for a folded section.'",
			"status REQUEST_ID && better-orchestrator dismiss REQUEST_ID FINDING_ID --reason 'Out of scope.'",
		},
		guide: coordinatingHelp,
	},
	"github-feedback": {
		summary: "Send selected GitHub findings to the linked writer.",
		usage:   []string{"github-feedback WORKER_ID --pr PR --head SHA --finding ID [--finding ID ...] [--submission-id ID]"},
		description: `Send selected failing checks or unresolved review threads to the linked
writer. The service rechecks the pull request head and the selected findings
before submitting a follow-up. This command only writes to the worker.`,
		options: `Observed findings
  --pr PR        Required. Use OWNER/REPO#NUMBER or a GitHub pull request URL.
  --head SHA     Required. Use the exact pull request head from inspection,
                 a 40- or 64-character lowercase hexadecimal SHA.
  --finding ID   Required. Repeat to select up to 20 finding IDs from
                 inspection.
  --submission-id ID
                 Required for a budgeted worker. Reuse this unique ID only
                 when retrying the same feedback to recover the receipt.`,
		examples: []string{
			`github-feedback WORKER_ID --pr "owner/repo#42" --head HEAD_SHA --finding FINDING_ID`,
			`github-feedback WORKER_ID --pr https://github.com/owner/repo/pull/42 --head HEAD_SHA --finding FIRST_ID --finding SECOND_ID`,
		},
		guide: coordinatingHelp,
	},
	"rename": {
		summary: "Change a worker's display name or run label.",
		usage:   []string{"rename --worker WORKER_ID [--name NAME] [--run LABEL]"},
		description: `Set the display name, run label, or both for a shared-service worker. Supply
at least one label option. Omitted labels keep their current values.`,
		options: `Worker labels
  --worker WORKER_ID
                 Required. Use the full worker ID.
  --name NAME    New display name, shortened to 40 characters. Pass an empty
                 string to use the checkout directory name.
  --run LABEL    New run label. Pass an empty string to clear it.`,
		examples: []string{`rename --worker WORKER_ID --name "Parser fixes"`, `rename --worker WORKER_ID --run ""`},
		guide:    coordinatingHelp,
	},
	"claim": {
		summary: "Link an idle, unowned worker to this conversation.",
		usage:   []string{"claim WORKER_ID"},
		description: `Link an idle, unowned shared-service worker to the current recognized
conversation without sending a task. Undelivered results from that worker can
then be picked up with wait --any.`,
		examples: []string{"claim WORKER_ID", "claim WORKER_ID && better-orchestrator wait --any"},
		guide:    coordinatingHelp,
	},
	"close": {
		summary: "Archive an idle worker owned by this conversation.",
		usage:   []string{"close WORKER_ID [--wait]"},
		description: `Archive an idle shared-service worker you own and print its worker ID,
name and where it went (the archive, TUI Ctrl+Y). CLI close requires the
worker's owning conversation. To archive a worker from a terminal without
a conversation, open better-orchestrator tui, select the worker, press F1,
and confirm with Enter when you are done with it.

Archiving saves the conversation. Worktree and branch removal has separate
checks. A local merge alone does not qualify. Check the close result to see
what was kept or removed. Local writer output in .bo-out/ at the worktree
root keeps both, even when Git ignores it.

For a worker still canceling, use --wait to wait up to 30 seconds for it
to become ready and then close it.`,
		options: `Options
  --wait         Wait up to 30 seconds for a canceling worker.`,
		examples: []string{"close WORKER_ID", "cancel WORKER_ID && better-orchestrator close WORKER_ID --wait"},
		guide:    coordinatingHelp,
	},
	"restart": {
		summary: "Restart a running request with another model.",
		usage:   []string{"restart REQUEST_ID --model NAME [--effort LEVEL] [--runtime RUNTIME]", "restart REQUEST_ID --effort LEVEL"},
		description: `Restart a working or stalled request of a worker of your conversation, or of
an unowned worker, with another model. The command cancels the request, waits
until the runtime stopped, saves a writer's partial changes as a WIP commit
(as cancel does) and hands its worktree and branch to a new worker. The new
worker runs the original task with a note that the partial work is in the
worktree and should be continued, not redone, and that it dissolves the WIP
commit once with git reset --soft HEAD~1 and commits everything with a proper
message; a read-only worker gets the same task without the note. The Git
broker runs that one reset only while HEAD is the WIP commit the service
recorded (never judged by its subject); every other reset is refused. The
review of the new request covers everything since the base the old request
started from, the WIP commit included, also when the new worker changes
nothing. It keeps the runtime unless --runtime is given, and the
role, read paths, check commands, commit option, review settings, --no-questions and stall
limit. --effort without --model keeps the model.

The old request ends canceled (canceled_by.action restart) with restarted_as
naming the new worker and request, which carries restart_of; the old worker
moves to the archive. The canceled result still needs confirmation. If the
response is lost, wait on the old ID and inspect restarted_as. A status read
during handover can lack the link. A second restart is refused.
A model or effort the runtime refuses, or a runtime that
is not signed in, is refused before the cancel and the request keeps running.
If the new worker cannot start after the cancel, the old worker keeps its
worktree and the answer says why. A finished or failed request is refused:
send a follow-up instead. A request whose review runs, and the reviewers of a
review panel, cannot be restarted. The service never restarts on its own.`,
		options: `New worker
  --model NAME       Codex family (preferred) or exact ID. A family selects
                     its newest catalog version. Use provider/model for
                     OpenCode.
  --effort LEVEL     Reasoning effort of the new worker.
  --runtime RUNTIME  codex, opencode, claude-code or copilot. Defaults to the
                     worker's runtime; another runtime starts without the
                     old model and effort unless given.`,
		examples: []string{"restart REQUEST_ID --model astra", "restart REQUEST_ID --model provider/model", "restart REQUEST_ID --effort high"},
		guide:    coordinatingHelp,
	},
	"cancel": {
		summary: "Cancel active and queued requests for a worker.",
		usage:   []string{"cancel WORKER_ID [--no-wip]"},
		description: `Cancel the active request and any queued requests for the specified
shared-service worker; a worker that another conversation owns is refused.
An unowned worker can be canceled by any caller. To stop automatic corrections,
cancel the writer. Use the review or verification worker's own ID to stop its
active request. The canceled request keeps its partial reply and records who
canceled it.

The answer lists canceled_request_ids and, beside it, canceled_requests: each
request it stopped, active or queued, with its kind (task, follow_up, review,
verifier, correction_round), belongs_to (the reviewed request or the root of a
correction chain) and started_by (coordinating agent, user or service). When a
correction chain was stopped, stopped_correction names its root request and
round; the root keeps its own status, so a completed task stays completed.

Once the runtime has stopped, a writer's remaining changes (tracked and
untracked files, not ignored ones) become one commit "WIP: <worker name>
(canceled)" on its branch, made through the Git broker. The answer's wip_commit
names it, and so does the request's status. Only while the writer is idle
and its worktree HEAD still matches wip_commit can git reset --soft HEAD~1
drop that commit and keep the changes. A writer started with
--commit never, a writer without changes and a read-only worker get no WIP
commit. With a merge in progress nothing is committed, and wip_message says
the merge was left in progress.`,
		options: `Partial changes
  --no-wip       Leave a writer's changes uncommitted in its worktree.
                 Off by default.`,
		examples: []string{"cancel WRITER_WORKER_ID", "cancel WRITER_WORKER_ID --no-wip", "cancel REVIEWER_WORKER_ID"},
		guide:    coordinatingHelp,
	},
	"serve": {
		summary: "Run the shared service in the foreground.",
		usage:   []string{"serve"},
		description: `Run the shared service for CLI and shared MCP clients until it is stopped.
The CLI starts the service automatically for commands that need it.`,
		examples: []string{"serve", "serve > service.log"},
		guide:    coordinatingHelp,
	},
	"mcp": {
		summary: "Run an MCP server over standard input and output.",
		usage:   []string{"mcp [--session ID] [--name LABEL]", "mcp --shared"},
		description: `Run an MCP server over stdio. By default it hosts a private session whose
workers are reachable by this MCP connection and visible in the TUI.
Use shared mode for MCP clients that should address the same workers as the CLI.`,
		options: `Service
  --shared       Use the shared service and ignore the private session options.
                 Off by default.

Private session
  --session ID   Resume a session. Use up to 64 letters, digits, dots, hyphens,
                 or underscores, starting with a letter or digit. The name
                 "shared" is reserved. The default comes from
                 BETTER_ORCHESTRATOR_SESSION, then the recognized conversation,
                 or a generated ID.
  --name LABEL   Display label. Defaults to BETTER_ORCHESTRATOR_SESSION_NAME,
                 then a label from the conversation or current directory,
                 or the session ID.`,
		examples: []string{"mcp", `mcp --session demo --name "Demo session"`, "mcp --shared"},
		guide:    coordinatingHelp,
	},
	"update": {
		summary: "Install the newest main build and restart the idle shared service.",
		usage:   []string{"update [--wait]"},
		description: `Install main with GOPROXY=direct go install. The update prints both builds
and tells each registered client how to load the new tools. A busy shared
service causes exit code 2.

After confirming the service, refresh installed public use-better-orchestrator
skills for Codex and Claude Code from the installed build. Skip missing files,
custom copies, links and Git checkouts. Update linked clones yourself.
Run update again after upgrading from an older updater without this step.`,
		options: `Service
  --wait   Wait up to two hours for shared workers to finish.`,
		examples: []string{"update", "update --wait"},
		guide:    coordinatingHelp,
	},
	"version": {
		summary:     "Print the build of this binary.",
		usage:       []string{"version [--json]"},
		description: "Print the module version, commit, date and dirty flag on one line.",
		options: `Output
  --json   Print the build as a JSON object.`,
		examples: []string{"version", "version --json"},
		guide:    coordinatingHelp,
	},
	"doctor": {
		summary: "Check the setup and name the fix for every problem.",
		usage:   []string{"doctor [--json] [--offline]"},
		description: `Check the binary, the shared service, the MCP registrations of Claude Code, Codex and
Copilot CLI, and the installed runtimes. Each check prints one line, with ✓ when it
passes, ✗ when something needed is wrong and · for a note, such as a runtime
that is not installed. A ✗ line is followed by the command that fixes it.
doctor only reads: it registers nothing, restarts nothing, writes no file and
starts no service. Its sign-in probes run the runtimes' own status commands,
which may touch those runtimes' caches. The exit code is 0 when every needed check
passes and 1 otherwise. Doctor checks main once for a different commit when online.
After an MCP change, the last line names the step of each registered client.`,
		options: `Output
  --json         Print the report as JSON: ok, and the checks with id, status
                 (ok, fail or note), summary and fix, and reconnect. Off by default.
  --offline      Skip checking main for a newer build.`,
		examples: []string{"doctor", "doctor --json"},
		guide:    gettingStarted,
	},
	"hook": {
		summary: "Record a Claude Code subagent event.",
		usage:   []string{"hook claude"},
		description: `Read a Claude Code SubagentStart or SubagentStop event as JSON from standard
input and record it locally for the TUI. Claude Code normally calls this
command as a configured hook.`,
		examples: []string{"hook claude < subagent-start.json", "hook claude < subagent-stop.json"},
		guide:    coordinatingHelp,
	},
}

const copilotConfigurationOptions = `

Copilot configuration
Repeat --mcp-server for each owner-configured MCP server needed.
  --skill NAME       Repeat for each owner-configured skill needed.
  --copilot-config isolated|user
                     Import the owner's servers, skills and instructions.
                     User mode requires empty server and skill lists.`

const reviewOptions = `Independent review options
  Review requires a writing request and at least one reviewer runtime.

  --reviewer RUNTIME[,model=NAME][,effort=LEVEL][,focus=FOCUS]
                     Add one of up to three independent reviewers. Each sees
                     the same snapshot in parallel. Focus is general (default),
                     correctness, tests, or security. Use either this option
                     or the single-reviewer options below.
  --reviewer-runtime RUNTIME
                     Choose one read-only reviewer. The runtime must be codex,
                     opencode, claude-code or copilot for either reviewer form.
  --reviewer-model NAME
                     Codex family (preferred) or exact ID for a reviewer.
                     Use provider/model for OpenCode. Defaults to the
                     reviewer's configured model.
  --reviewer-effort LEVEL
                     Reasoning effort for a single reviewer. Codex accepts low,
                     medium, high, xhigh, max, or ultra when the model supports
                     it. OpenCode uses model-supported levels. Defaults to
                     the runtime's setting. Claude Code uses its configured
                     model and effort. Without --reviewer-runtime, model and
                     effort change only that field of a profile's single
                     reviewer.
  --verify-findings  Ask a separate verifier to try to refute each finding
                     against the same snapshot. Use --verify-findings=false
                     to disable saved verification. Only confirmed
                     findings are eligible for correction after completed
                     verification. Incomplete verification keeps all findings
                     eligible.
  --verifier RUNTIME[,model=NAME][,effort=LEVEL]
                     Override verifier settings when verification is enabled.
                     By default, use the first reviewer's runtime with that
                     runtime's default model and effort. Set model=NAME
                     to choose a different model.
  --correction-rounds N
                     Allow up to N automatic correction rounds on a writing
                     request with a reviewer. N must be a positive integer.
                     Omit for manual follow-up.`

const correctionRoundsHelp = `Review and correction rounds
  The first independent review is round zero. A correction round sends the
  findings to the original writer, asks it to fix them and rerun relevant
  tests, then reviews the resulting changes again. Each round uses model
  tokens for both writing and review, plus verification when enabled.

  The limit is a maximum. There is no separate application cap. A limit of
  100 permits up to 100 corrections and stops sooner when the review is clean,
  verification leaves no confirmed findings, or another stop reason applies.
  The loop can stop on unchanged code, incomplete or stale review evidence,
  a failure, an unavailable writer, a change of ownership, an intervening
  request, cancellation, or a service interruption or restart.

  Save a limit with the reviewer settings in a worker profile or set it on
  the request. An explicit limit overrides the profile's limit. In MCP, set
  reviewer.correction_rounds.

  To stop the loop, run better-orchestrator cancel WRITER_WORKER_ID. Cancel an
  active reviewer or verifier separately using its own worker ID. Use status
  or changes with the writing request ID to inspect the recorded stop reason.

  Read more in ` + docsURL + "reference.md#bounded-correction-rounds"
