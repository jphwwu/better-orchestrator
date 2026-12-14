# Copilot CLI workers run in Copilot's own sandbox

**Accepted for ticket #11, December 14, 2026; writers added with ticket #12 the same day.** Measured with Copilot CLI 1.0.125 on macOS 27.

Copilot CLI brings a sandbox for the commands it runs. Better Orchestrator treats it like Codex's: the runtime runs the commands, and the service decides the policy. It does not run Copilot's commands itself in the host sandbox of [ADR 0009](0009-network-boundary-for-worker-commands.md), because Copilot offers no way to hand a command's result back: an allowed request runs the command again, and a refused one tells the model that nothing ran.

Every Copilot process of a worker, also one that restores a session or only lists models, starts with `--sandbox` and a `settings.json` the service writes into the worker's own `COPILOT_HOME`.

- **Closed unless listed.** The policy lists what a worker reads and writes, per role. Copilot's defaults that open more are off: the writable working directory, the developer tool directories (they include credentials and the user's own caches), the GitHub login for `git` and `gh`, the Keychain and the bypass.
- **No network.** Outbound and local connections are off. There is no list of allowed hosts or URLs.
- **Git metadata is readable, never writable.** That covers the shared Git directory, the worktree's own Git folder and its `.git` pointer. Writers stage, commit and merge through a tool of the service (below). No other MCP server starts.
- **Checked, not assumed.** Copilot drops settings it cannot use, runs commands under its defaults and does not tell its client. A value of the wrong type leaves a warning in its log, an unknown key or broken JSON leaves none, so the log cannot prove that a policy holds. The service therefore asks every session for `/sandbox policy` before its first prompt and compares the answer, section by section, with what it wrote and with the few paths this release is known to add: seven system directories, its own logs and skills, and the session's own `files`, `research` and event log. A line the service does not know fails the check too. Copilot answers the command itself, without a model call, credits or an entry in the stored session; an answer that comes with a model call, a tool, a question or an error does not count. A session whose answer differs does not open.
- **Private directories cannot be swapped.** Copilot resolves the policy's paths again for every command. A command that could replace one of its writable directories with a link would open the link's target for the next command, and it did (measured). The directories above the worker's temporary and cache directories are therefore closed for writing while a worker uses them, and the service refuses a link in place of any of its own files. The temporary directory lies in `/private/tmp` and not in the worker's home: a JVM binds a Unix socket in it when Mockito attaches to its own test JVM, and the socket's path must stay below 104 bytes. For the session directories, which Copilot opens itself, Copilot drops the grant once they are links (measured).
- **The state directory must not lie in a system directory.** A state directory that holds the worker's own directories cannot be denied, because a denial wins over every grant. It stays closed only while nothing opens it, so a worker does not start when the state directory lies in one of the directories Copilot opens by itself, such as `/usr/local` or `/opt/homebrew`. Copilot also opens `/Library`, `/private/etc` and a few more system directories that its report does not list (measured); they count too.
- **One process per home.** The service notes the process group and its leader's start time in the home. It opens or removes a home only when that group is gone; a group whose leader has another start time is another program's. A note it cannot read stops both, and the service never signals a process from the note.
- **Only listed variables.** Commands inherit the environment of Copilot's process. A worker gets the variables the other runtimes get (path, user, locale, proxy, certificates, toolchain paths) and those the service sets, nothing else: no token, no `GIT_DIR` or other Git variable from the service, no `COPILOT_` variable.
- **Stored sign-in only.** Copilot could also sign in with `COPILOT_GITHUB_TOKEN`, `GH_TOKEN` or `GITHUB_TOKEN`, but every command of the worker could read the token. So a worker uses the login `copilot login` stored, and the sign-in check before a start asks under the same conditions: a setup that has only a token is refused there. The quota display still follows Copilot's own order, because it runs no worker; while one of the variables is set, a Copilot CLI worker shows no quota, since it may be another account's.
- **One answer per command.** When Copilot could not sandbox a command, it asked for the same command again with the same tool call ID and ran it unconfined once allowed. The second request for an ID is refused, whatever the first answer was.

## Writers

**The Git tool.** A writer's Copilot gets one MCP server of the service in `session/new` and `session/load`, as in [ADR 0012](0012-opencode-shell-tool.md): HTTP on a random loopback port, with a random token that only the ACP pipe carries. Its one tool, `worktree_git`, hands a command line to the Git broker of the other runtimes, and the broker alone decides. The result is the tool call's own, the turn goes on, and a commit happens once (measured, also with the sandbox on). One server belongs to one Copilot process. A call belongs to the request that runs when it arrives; before, after and between requests it runs nothing and is answered at once. Calls run one after the other, each tool call ID once, and a request ends only after its calls are answered. Copilot opens a session even when the server does not connect (measured), so a writer's start waits for the connection and fails with the reason otherwise.

**Permission requests.** The service answers each one by a fixed table and never with `allow_always`:

| Request | Answer |
| --- | --- |
| Edit of one file in the worktree or the private directories | Allowed, in the measured form only |
| Edit elsewhere, through a link that leads out, of a `.git` file or of `.codex` and `.agents` | Refused |
| Shell command | Allowed; it runs in Copilot's sandbox |
| Shell command with a Git write | Refused; the reason names the Git tool |
| Second request for one command | Refused, whatever the first answer was |
| Path outside the worktree that the sandbox opens for reading | Allowed |
| URL, any other kind, any other form | Refused |

**A refusal does not end the turn** (owner's decision, December 14, 2026). The service answers with a JSON-RPC error. The operation does not run, Copilot goes on, and other calls of the same step are unaffected (measured). `reject_once` would end the turn. The model learns only that a permission was denied, so the request's step is `declined` with the reason, and the reply lists what was refused. Should a release end the turn after an error, a writer's request fails and names the operation: no model call follows the refusal then, while `stopReason` is `end_turn` in every case.

**`--deny-tool`** lists every Git subcommand the broker knows as a write. It also catches `git -C DIR push` and a push in a longer line (measured), sends no permission request and does not end the turn. It is the first barrier only: a write in a script or one that depends on its arguments meets the table or the sandbox.

**The worktree cannot be replaced.** A writer could move its worktree away and leave a link in its place, and the next command would write where it leads (measured). Every worktree of a Copilot writer therefore lies in a directory of its own, `worktrees/<worker>/<worker>`, which is closed for writing (mode 0500) and which the sandbox does not let the worker open. Only the service opens it, to remove the worktree. With that, moving, removing and replacing the worktree or its directory fail, and a later command, an edit and the Git tool write in the real one (measured). Considered and rejected:

- *Closing the shared `worktrees` directory:* every start and removal of any worker would have to open it, and a background command of a Copilot writer could use that moment.
- *Comparing device and inode before every answer:* commands that run at the same time slip through.

A worktree that another runtime's writer had before, directly in `worktrees`, has no such directory, so a Copilot writer does not start in it.

**Agent settings.** Codex starts programs from `.codex` outside every sandbox, so no writer may write it or `.agents`. Copilot silently drops a read-only rule for a path that does not exist, and a rule for an existing directory holds in every letter case (both measured). The service therefore creates both directories, empty, where they are missing. Git does not see an empty directory. A merge keeps the directories when it empties them. A repository in which one of them is a file or a link gets no Copilot writer.

**Builds.** The policy opens the toolchains and dependency caches of the host sandbox for reading, chosen by the same code (`sandbox.NewBuildAccess`), and sets the same variables. A Node.js installation in the home directory, such as one of nvm, is added without npm's global configuration. Credential files stay denied, and no shared cache is writable.

The check reads text made for people, so it holds for the pinned release only. The pin refuses every other release, and the boundary test (`internal/copilot/sandbox_real_test.go`) belongs to every change of the pin.

[What a Copilot CLI worker may do](../worktree-commands.md#copilot-cli-workers)
