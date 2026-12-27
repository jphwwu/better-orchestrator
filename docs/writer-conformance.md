# Writer conformance matrix

The critical flows of a writing worker run against every writing runtime through the compiled service, its CLI, a real isolated Git repository and a deterministic fake CLI or local model server. Nothing calls a real runtime or provider, no test touches the shared service or the real `HOME`, and every case is released by a barrier (a held turn, a gate file, a scenario variable), not by a sleep. The cases run in the regular check and in the shards of `scripts/check.sh`: each test owns its state directory, repository and service.

The read-only counterpart is `TestWorkerRuntimeConformance` (the worker seam with the real adapters) and `TestWorkerRuntimePolicyConformance` in `integration/runtime_conformance_test.go`. The matrix below adds the compiled-service writer flows in `integration/writer_conformance_test.go`.

## What each fixture counts

Every fixture reports what its runtime actually received, so a recovery that starts work again shows:

| Runtime | Fake | Prompts (one per turn that reached the runtime) | Actions (`.fixture-actions` in the worktree) |
|---|---|---|---|
| Codex | the installed Codex App Server against a local fake model server (`writerModel`). The fixture disables plugins so a network Git helper cannot outlive the service during crash tests. No real provider is called | the first model call of each turn | one `exec_command` of the write task |
| Claude Code | a script that speaks the writing control protocol (`fakeClaudeWriter`) | one line per received task in `.fixture-prompts` of the worktree, with the process ID | the write task |
| OpenCode | the ACP fixture of `opencode_test.go` on the model `opencode-go/conformance-writer` | one line per `session/prompt` in `.fixture-prompts`, with the process ID, in a repository that commits `.fixture-record` | the write task |
| Copilot | `copilottest` | the `session/prompt` lines of its log (without the service's `/sandbox policy` probe) | a `Run` step of the write task |

A commit by the worker is simulated the same way for all runtimes, as in the existing writer tests: the test commits the worktree (`checkpoint`), so only the Git state is compared, not a runtime's tool.

Fixture cleanup records a live process birth identity and verifies its ownership again before signaling it. OpenCode reports the birth identity alongside the prompt because its ACP process runs in its private runtime directory.

## The matrix

`F` follow-up, `C` cancel during a turn, `A` crash after the prompt was accepted, `B` crash before it was accepted, `P` pending approval (cancel and crash), `D` delivery of the interrupted result.

| Flow | Test | Codex | Claude Code | OpenCode | Copilot |
|---|---|---|---|---|---|
| F start and follow-up, commit kept, second worker independent | `TestWriterConformanceFollowUp` | yes | yes | yes | yes |
| C cancel during an active turn: partial reply, checkpoint, WIP commit, other worker, follow-up | `TestWriterConformanceCancelDuringATurn` | yes | yes | yes | yes |
| A crash during a held turn: `interrupted`, partial reply, IDs, commit, files, no process left, no repeat, explicit retry once | `TestWriterConformanceCrashAfterThePromptWasAccepted` | yes | yes | yes | yes |
| B crash while the runtime has not taken the prompt | `TestWriterConformanceCrashBeforeThePromptWasAccepted` | yes | yes | yes | yes |
| P cancel and crash with an open approval | `TestWriterConformanceApproval` | yes | yes | yes | no (cannot ask) |
| D interrupted result through the delivery bundle: two waits, receiver without ack, older client, ack | `TestWriterConformanceDeliveryOfAnInterruptedResult` | yes | yes | yes | yes |

A runtime that its host cannot run skips with its reason: Codex needs an installed Codex (or `BETTER_ORCHESTRATOR_TEST_CODEX`), the others the macOS sandbox.

### Differences with an expectation

- **B, startup before prompt acceptance.** OpenCode and Copilot gates can hold session provisioning, so recovery records an interrupted start and rolls back a clean checkout. Copilot also waits until its process has reached the gate. Codex opens with the first turn. Claude Code opens during worker startup, but the fake's `--print` gate is reached inside `Run`; the observed gate marker proves the start has completed before the crash. The latter two keep their checkout and accept an explicit follow-up. Every gate prevents prompt acceptance until released.
- **C, what happens to the process.** A cancel ends Claude Code's turn process and Copilot CLI's process (ADR 0015: the service ends it and the next request loads the session). OpenCode answers the cancel and keeps process and session. Codex's held model call ends with the interrupt (`cancelEnds`, `heldEnded`).
- **P, approvals.** Copilot CLI cannot ask for approvals (`Capabilities.Approvals` is `No`: an answer cannot change what the sandbox allows). The OpenCode fixture asks for a background shell command through `session/request_permission`, as the installed OpenCode does, and runs it only after an allow.
- **A, a process that outlives the service.** The Claude Code fake can outlive a killed service. The matrix restarts the service first and requires its old processes to be gone (the recovery guarantee of [ticket 131](https://github.com/jphwwu/better-orchestrator-tickets/issues/131)). A failure there is a product finding. Test cleanup signals only a process whose birth identity and fixture ownership are still established. The Claude fake's hold is bounded to 120 seconds.
- **A, after the restart.** OpenCode's fixture has no `session/resume`, so the retry opens a new session with excerpts; the matrix matches prompts by the task they contain.

## Existing tests the matrix reuses

| Flow | Existing tests |
|---|---|
| Start and follow-up | `TestCopilotWorkersRunThroughCLIAndMCP`, `TestInstalledClaudeCodeAndCodexWritingWorkersUseIndependentCheckouts`, `TestCodexAndOpenCodeWritingWorkersUseIndependentCheckouts`, `TestOpenCodeWritingFollowUpAfterACompletedTurnRunsOnTheWorkersModel`, `TestWritingFollowUpRequiresItsOriginalCheckout` |
| Cancel | `TestCancelSelectedWorkerAndInspectPartialWorkFromTUI`, `TestCancelWriterWIPAcrossCLIAndMCP`, `TestCancelStartingWorkerFromCLI`, `TestCancelWhileAppServerWithholdsTurnStartAcknowledgement`, `TestOpenCodeFollowUpAfterACancelRunsInTheSameSession`, `TestOpenCodeCancelThatIsNotAnsweredEndsTheProcess`, `TestClaudeCodeWritingControlProtocol/CancelPendingApproval` |
| Crash and recovery | `TestCrashRestoresHistoryAndReceiptsWithoutReplayingWork`, `TestCrashRetainsPartialWorkerReply`, `TestCrashExpiresTheDisplayedApproval`, `TestCopilotWorkerRestoresItsSessionAfterAServiceCrash`, `TestOpenCodeRecoveryResumesTheOwnedNativeSession`, `TestServiceRestartKeepsModelAndLatestRequestAfterInterrupt` |
| Delivery (ADR 0010) | `TestDeliveryBundleHoldsThreeResultsUntilTheReceiverAcksIt` (receiver without ack), `TestDeliveryGivesTwoWaitsOfOneConversationTheSameBundleAndNoResultTwice` (two waits), `TestDeliveryBundleSurvivesAServiceRestartBetweenSendAndAck`, the `TestOlderClients…` tests (stale clients), `TestDeliverySurvivesRestartAndIncludesTheInterruptedRequest` |

The delivery tests use a Codex-scripted worker; the matrix repeats the interesting case, a result a crash interrupted, for every writing runtime.

## Continue after an interruption

`writer_continuation_test.go` runs Codex and Copilot CLI with their real broker commands. Each case checks `worktree_recovery`, continues the writer, and compares files and history; each case with a restart reads it within 30 seconds after the service answers again.

| Interrupted | Test |
|---|---|
| Cancel: changed, staged and untracked files in the WIP commit, its dissolution with `git reset --soft` | `TestWriterContinuationAfterACancel` |
| Crash after the WIP commit, before the service recorded it | `TestWriterContinuationAfterACrashBeforeTheWIPIsRecorded` |
| Crash while the broker's `git add` runs: the worktree stays held, then no commit and the same uncommitted work | `TestWriterContinuationAfterACrashDuringAGitStep` |
| Merge conflict left by a crash, also by an older service: neither completed nor aborted | `TestWriterContinuationOfAMergeConflict`, `TestWriterContinuationOfAnOlderServicesMergeConflict` |
| Crash while the service's check runs: its processes are ended, the follow-up's check passes | `TestWriterContinuationPassesTheInterruptedCheck` |

Handover between processes (receiver abort, late read, no answer, two receivers) is covered by flow D above and by [Unconfirmed prompts](#unconfirmed-prompts).

## Unconfirmed prompts

`TestWriterUnconfirmedDispatch` uses the scripted App Server and fake Copilot CLI. Both log their PID after decoding the prompt and withhold the first turn notification, prompt echo and response. The test stops the service or runtime before releasing an append to a tracked file and after observing it (eight cases). Two more cases stop either process after Copilot commits the append through the service's Git broker. The test checks the prompt count, bytes, HEAD, receipt and saved result independently, including after a lost ack response. Copilot writer cases require macOS.

`TestWriterCrashAfterLostReceiptBeforePrompt` breaks the start response pipe and crashes before dispatch. `TestLateBundleReaderAcrossServiceCrash` leaves a CLI pipe unread while a second receiver obtains the same bundle, then restarts without confirmation. See [recovery guidance](coordinating-agent.md#recover-a-writer-after-a-lost-response).

### Replay a delivery schedule

`TestDispatchDeliveryMatrix` exercises the core's submission, queue, completion, wait and confirmation paths in memory. Seeds 0000–1151 cover 24 orders of four acks × two wait orders per owner × twelve positions for concurrent receipt replay. A hands the worker to B. Each gets a targeted ID and a bundle ID. The test checks actual dequeued tasks, request identities and delivery flags against the expected effects of each ack. A's delayed confirmations cannot deliver B's results. B's targeted confirmation preserves the issued bundle.

`TestDispatchDeliveryCrashBoundaries` adds twelve disk-backed cases, one restart at each replay position. The log shows the seed and actions through the first failing check. From the repository root, substitute the failing subtest name in the matching command to reproduce its trace offline.

```sh
go test -count=1 -v ./internal/core -run '^TestDispatchDeliveryMatrix$/^seed_0143$'
go test -count=1 -v ./internal/core -run '^TestDispatchDeliveryCrashBoundaries$/^seed_0085$'
go test -count=1 -v ./integration -run '^TestWriterUnconfirmedDispatch$/^copilot$/^after-commit$/^service$'
```

## Cross-surface checks

`TestSurfaceConformance` exercises CLI, MCP and TUI on the same fixtures, including older delivery peers. With Go dependencies already installed, run `GOPROXY=off GOSUMDB=off go test -count=1 -run '^TestSurfaceConformance' ./integration`. To add a queue case, arrange the queued request once and give `inspect` the expected worker status, request status and visible terminal text. Change the expectation in one place. Keep the deliberate owner, missing-ID and exchanged-status mutations, which must each fail the comparison for their own reason.

After a service crash, wait for the affected writer's runtime records and Git marker. Completion of a different worker cannot establish that this writer recovered. A hold remains a blocker. To exercise 100 cleanup cycles, run `TestRuntimeCleanupOneHundredCycles` with `BETTER_ORCHESTRATOR_TEST_RUNTIME_CLEANUP_100=1`. Each cycle uses two local services and fake runtimes.

## Offline load and cost checks

`TestOfflineWriterSoakSmoke` exercises the short path. For a longer local run set `BO_OFFLINE_WRITER_SOAK_DURATION` and a separate scratch cap in `BO_OFFLINE_WRITER_SOAK_MAX_MIB`. Allow for the entire duration in the test timeout. The scripted writer harness cannot establish native eight-hour reliability.

`BenchmarkIdleReaders` compares a live reader with a restarted service using synthetic workers. A restart can lose native context. This is a measurement fixture, not an idle release policy.

For paired Copilot costs run `go run ./scripts/costcompare FILE`. See the input example in `scripts/costcompare/testdata`. The tool reads counters only. It reports incomplete evidence when a counter is missing. Synthetic examples cannot establish provider savings.

## Gaps

The unconfirmed prompt cases cover Codex and Copilot. The real broker commit in this window covers Copilot only. The four-runtime matrix above still uses a test-created checkpoint.
