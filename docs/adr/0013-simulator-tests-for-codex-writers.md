# Codex writers run listed simulator tests through the service

**Status: accepted on December 10, 2026.** Ticket 02 of the worker-environment spec.

The Codex sandbox cannot reach CoreSimulator, and an accepted Codex escalation would run the command with no sandbox at all, so Better Orchestrator never accepts one. A Codex writer started with `--simulator-tests` gets the dynamic tool `worktree_simulator_test`. The service runs a command that the repository's list `.better-orchestrator/simulator-tests` in the worktree's base commit covers, itself, once, with a heavy-command slot, in a variant of the host sandbox (ADR 0009) for simulator tests. The list needs no TUI confirmation, because only a commit that exists before the request can change it (Q10 in [decisions](../decisions.md)). Only `xcodebuild` with the actions `test`, `test-without-building` and `build-for-testing` and a simulator destination can be listed; `simctl` and `xcrun` never.

## The profile

The host profile plus, and nothing else:

- `mach-lookup` of the global names with the prefix `com.apple.CoreSimulator.`, `com.apple.PowerManagement.control` and `com.apple.dt.instruments.dtarbiter.xpc`, and of the XPC service `com.apple.dt.instruments.dtsecurity.xpc`;
- `network-outbound` to the socket of the user's testmanagerd (`/private/var/tmp/com.apple.launchd.*/com.apple.testmanagerd.unix-domain.socket`), no other socket and no network;
- reads of `~/Library/Developer/CoreSimulator`, `~/Library/Developer/Xcode/SDKToSimulatorIndexMapping.plist` and the cryptex mounts in `/private/var/run/com.apple.security.cryptexd/mnt`, where the simulator runtimes live;
- `/dev/ptmx` and the command's own pseudo-terminals (`com.apple.sandbox.pty` extension);
- `signal` to processes outside the sandbox and `process-info-pidinfo` of processes Seatbelt counts as `others`;
- the temporary files of the asset catalog compiler's agent in `/private/tmp` (a UUID directory and `Untitled-*.uicatalog`).

xcodebuild and its tools get a private `CFFIXED_USER_HOME` in the private temporary directory, with a link to the user's `~/Library/Developer/CoreSimulator`, and `SWIFTPM_MODULECACHE_OVERRIDE` in the private cache directory, so their caches stay private.

## Evidence

Measured on December 10 and 11, 2026 on the owner's Mac (macOS 27.0.1, Xcode 27, iOS 27.0 simulator runtime) with the BetterQuit app's `BetterQuitIntentTests` (14 tests, one skipped), a copy of the repository, a simulator created for the probe and DerivedData in a temporary directory, run through `sandbox.RunSimulatorTest`:

- With the rules above, `xcodebuild test-without-building` on a booted simulator succeeded in 8 seconds, and `xcodebuild test` with fresh DerivedData on a shut-down simulator (xcodebuild booted it through CoreSimulator) built and tested in 38 seconds. A Run Script build phase added to the test target could neither write outside the worktree (`file-write-create` denied) nor connect to 1.1.1.1:443 (`network-outbound` denied), and the test still succeeded.
- Without `com.apple.PowerManagement.control`, `xcodebuild test` stops with "Failed to prevent system sleep".
- Without `com.apple.dt.instruments.dtarbiter.xpc` or without `com.apple.dt.instruments.dtsecurity.xpc`, DTServiceHub fails to bless its service hub and the test runner hangs until the timeout ("The test runner hung before establishing connection").
- Without `process-info-pidinfo` of `others`, xcodebuild's `proc_pidinfo` of the test runner is denied and the runner hangs the same way. `(require-not (target same-sandbox))` would also work, but opens the arguments and environment of every process of the user (`kern.procargs2`); `(target others)` keeps them closed (`sandboxtest.AssertArgumentsClosed`). Signals with `(target others)` do not reach a plain process of the user, so `signal` keeps `require-not same-sandbox`.
- Not needed: `com.apple.testmanagerd.control` (a denial is logged, the test passes), `com.apple.CoreDevice.CoreDeviceService`, `com.apple.tccd.system`, `com.apple.windowserver.active`, `com.apple.logd.events` and the syslog socket (denied, without effect).
- Swift packages and macros run their own `sandbox-exec`, which cannot start inside Seatbelt; `-IDEPackageSupportDisableManifestSandbox=YES` and `'OTHER_SWIFT_FLAGS=$(inherited) -disable-sandbox'` turn it off and keep the build inside this profile. The tool's description names both.
- The tests keep this: a command that writes outside the worktree and the private directories, or connects to a host, fails with a Seatbelt denial (`TestRunSimulatorTestDeniesWritesOutsideAndTheNetwork`).

## Consequences

- **The limit.** Processes that CoreSimulator starts in a simulator, the app and the test runner among them, run outside Seatbelt and can write anywhere the user can and reach the network. Worker code that a listed test runs can therefore leave the sandbox through the simulator, as with a granted or allowed test command for Claude Code and OpenCode (decision of December 1, 2026). The process information and the Instruments security service widen the profile only for processes the simulator already exposes this way. The list is the owner's decision per repository.
- **Signals.** A listed test can send signals to the user's processes outside the sandbox, as xcodebuild needs for the test runner. That includes the Better Orchestrator service and other workers' processes: a listed test can end them. It cannot read their arguments or environment.
- **No escalation.** An escalation request for a simulator command is declined and the worker is steered to the tool, like the Git broker.
- Copilot gets no simulator. OpenCode and Claude Code keep their paths (Allow once, command grants, trusted commands).

## Considered options

- **Accept the Codex escalation.** Runs the command without any sandbox; rejected.
- **Let the service boot the simulator outside the sandbox.** Not needed: the boot that xcodebuild starts through CoreSimulator works from inside the profile.
- **TUI confirmation of the list**, like trusted commands. Rejected by the owner on December 10, 2026: a list in the base commit can only change through a commit before the request, and night runs must run unattended.
