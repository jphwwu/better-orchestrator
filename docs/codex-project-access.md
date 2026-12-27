# Codex project access on macOS

**No native Codex release is qualified for project-only access.** The service rejects restricted Codex starts, including the default runtime, before discovery. The backend also refuses a restricted descriptor on open and on every request, including reuse of an ordinary thread. A restricted worker cannot restart as Codex or add an independent reviewer or verifier. A read-only reviewer on an ordinary start can read outside the project. Clearing MCP servers leaves that file access unchanged.

Keep the restriction on both preview and start. If you need isolation, use a separate account or VM containing only the intended files. See [project access](worktree-commands.md#project-access) for the supported combination and its limits.

## Offline evidence

The following check uses a local shell peer over the App Server's stdio transport. It requires macOS, cgo, Git and Seatbelt. It runs without a model, provider connection or Codex installation.

```sh
go test -count=1 -run '^TestProject(Boundary|OnlyNever)' ./internal/codex
```

The candidate applies a deny-by-default Seatbelt profile to the peer and its children. The peer gets an empty private home and scratch directory, a fixed PATH and locale, and no inherited environment. Both roles can read the checkout and explicitly granted input directories. Only the writer can write in the checkout. The profile closes Git and agent configuration entries named `.git`, `.codex` and `.agents`, denies hard-link creation and leaves networking closed.

The loader can read the root directory itself, system libraries under `/usr/lib` and `/System/Library`, and the OS image under `/System/Volumes/Preboot/Cryptexes/OS`. The probe also opens `/dev/null`, the peer executable, `/bin/bash` and `/bin/cat`. The build joins three source fragments into a runnable shell script and executes it. The writer stages the product through the service's Git broker. Only that broker needs access to the shared Git directory.

The first initialize message carries no worker data. Before further writes, including history excerpts and prompts, the transport checks the running executable, directory identities and kernel answers for the granted roots, their parents and protected paths. Errors stop the write. The probe rejects pre-existing hard links and special files. It checks actual reads against synthetic files in another checkout, shared Git data, the home, instructions, MCP configuration and a link out of the checkout. The expected reply and tool output contain only allowed values. A separate probe checks that another process’s synthetic environment marker is visible to the test harness and inaccessible to both roles. The checks also exercise a wider sandbox, a replaced input directory, a changed link count, a prior home, incompatible policy replies and separate receivers.

## What remains unverified

These probes use controlled, synthetic directories. The kernel queries sample paths. They cannot establish the absence of every other grant or prevent another process with the same account from changing a file during a turn. Native provider access, authentication, process cleanup, nested sandboxes, file tools, hooks, MCP discovery and builds with native toolchains remain unverified. The offline profile has no provider transport or sign-in access.

Before supporting any release, separately authorize native testing and record the exact OS and CLI builds. Repeat allowed reads, a local build and a brokered Git write alongside each relevant denial on real readers and writers. Check startup, reopened history, retries, reviewers and verifiers, including changed paths and versions. Inspect tool output, replies and stored history for marker leaks. Keep any untested combination blocked.
