# Set up a Mac for workers on GitHub Copilot

Claude Code coordinates, all workers run on Copilot models. This page installs one fixed build, checks it and lists what a check at home cannot show for a company Mac.

## 1. Install a fixed build

You need Go, Git, Claude Code and [Copilot CLI](https://github.com/github/copilot-cli) 1.0.125 or a later 1.0 patch. Sign in with `copilot login`.

```sh
GOPROXY=direct go install github.com/jphwwu/better-orchestrator/cmd/better-orchestrator@COMMIT
```

Replace `COMMIT` with the full SHA of the build you want. `better-orchestrator update` installs the newest `main` and leaves the fixed build, so do not run it while you want to stay there. `better-orchestrator version` names the installed build.

Register it with Claude Code, then restart Claude Code or use **/mcp → Reconnect**:

```sh
claude mcp add --scope user better-orchestrator -- "$(go env GOPATH)/bin/better-orchestrator" mcp --shared
```

After a change of the build, stop the old service once no worker is busy (`better-orchestrator ps`): `better-orchestrator doctor` names a service on another build and the command that ends it. The next call starts the new one.

## 2. Run the self-test

```sh
curl -fsSLO https://raw.githubusercontent.com/jphwwu/better-orchestrator/COMMIT/scripts/copilot-selftest.sh
bash copilot-selftest.sh
```

It runs `doctor`, checks that the model is offered, lets a read-only worker answer and a writer edit, pass a check and commit in a temporary repository, and closes both workers. It takes under a minute and costs about one AI credit. Name another model as the argument. `RUNTIME=opencode bash copilot-selftest.sh` does the same through OpenCode, with `github-copilot/claude-haiku-5.5`.

| It says | Do this |
| --- | --- |
| `not signed in` or `GitHub rejected the stored login` | `copilot login`; a worker that failed meanwhile takes its task again as a follow-up |
| `does not offer MODEL` | `better-orchestrator models --runtime copilot`, then pass one of the listed models |
| `did not answer session/new in time` | check the network, the proxy and an open keychain dialog |
| `is refused` with a Copilot CLI version | `copilot update`, or `brew upgrade --cask copilot-cli` |

## 3. Work with it

- Choose the model by the [measured costs](coordinating-agent.md#tokens-and-cost-per-request): a cheap one for clear tasks and research, a stronger one for hard changes and the deciding review.
- Set `max_credits` on every start, about twice what the task should cost. At the cap a writer's changes are kept as a WIP commit.
- Give a writer a check (`mvn -q test-compile`, `go vet ./...`). A Copilot worker's own commands have no network and no localhost; the check can reach a test database with [`--env-file` and `--allow-localhost`](coordinating-agent.md#give-a-writer-a-test-database).
- After a lost connection or a service restart the worktree is kept: send the worker a follow-up that says what happened.

## Known limits

- **A test that opens a port** (a Spring Boot server test, for example) fails in a Copilot worker's own commands, which have no localhost. Run these tests yourself after each merge.
- **`./gradlew` is blocked** in the worker sandboxes; `./mvnw` works once its Maven is below `~/.m2/wrapper/dists`.
- **A repository below `$TMPDIR`** is hidden from the commands of an OpenCode writer: `git status` answers `not a git repository`. Keep repositories elsewhere.
- **A lost connection** can look like something else: an OpenCode worker then may report `mode not found`. Check the network and start again.
- **After a check that failed for a reason outside the code**, `review` refuses that request. Send the writer a follow-up that changes nothing, then review the new request.
- **A refused step** tells the model only that permission was denied. The reason is in the request's steps, for you to read.
- **A writer that stays open for more than three days** can lose directories below `/private/tmp` to the cleanup of macOS. The empty `protected` directory the service makes again, while the writer runs and after a crash, and its temporary directory stays closed. If the cleanup takes more than that, the worktree stays locked until the Mac restarts; no work is lost. Close writers when their work is merged.
- **Some models start subagents** whose text appears piece by piece in the message history. The final reply is complete.

## What this cannot promise for a company Mac

- **Models.** An organization decides which Copilot models its members get. The list and the prices can differ from the ones measured here.
- **Policies.** Managed settings of Copilot CLI, a proxy, a certificate of the company, endpoint protection or a blocked `sandbox-exec` were not tested.
- **MCP servers and content exclusions** that the organization sets for Copilot were not tested.
- **Quota.** `account_quotas` was measured with a personal plan; an organization's pool can look different.
