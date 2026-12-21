# Writer conformance matrix

The critical flows of a writing worker run against every writing runtime through the compiled service, its CLI, a real isolated Git repository and a deterministic fake CLI or local model server. Nothing calls a real runtime or provider, no test touches the shared service or the real `HOME`, and every case is released by a barrier (a held turn, a gate file, a scenario variable), not by a sleep. The cases run in the regular check and in the shards of `scripts/check.sh`: each test owns its state directory, repository and service.

The read-only counterpart is `TestWorkerRuntimeConformance` (the worker seam with the real adapters) and `TestWorkerRuntimePolicyConformance` in `integration/runtime_conformance_test.go`. The matrix below adds the compiled-service writer flows in `integration/writer_conformance_test.go`.

## What each fixture counts

Every fixture reports what its runtime actually received, so a recovery that starts work again shows:

| Runtime | Fake | Prompts (one per turn that reached the runtime) | Actions (`.fixture-actions` in the worktree) |
|---|---|---|---|
| Codex | the installed Codex App Server against a local fake model server (`writerModel`); no real provider is called | the first model call of each turn | one `exec_command` of the write task |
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

- **B, where the worker is admitted at start** (Claude Code, OpenCode and Copilot: `worker.Backend.PreparesAtStart`). The service stops while the worker starts, so recovery records a failed start: the request is `interrupted` with "Startup was interrupted…", the checkout is rolled back and a retry is a new start. The rollback only removes a clean checkout, so the gate is a file committed in the repository's base that no one edits afterwards. Codex opens its session with the first turn, so there the worker and its checkout stay and a follow-up retries (`rollsBack` in the fixture). Copilot's gate is observed (its process started and stalls) before the crash; the others use the existence of the worktree as barrier.
- **C, what happens to the process.** A cancel ends Claude Code's turn process and Copilot CLI's process (ADR 0015: the service ends it and the next request loads the session). OpenCode answers the cancel and keeps process and session. Codex's held model call ends with the interrupt (`cancelEnds`, `heldEnded`).
- **P, approvals.** Copilot CLI cannot ask for approvals (`Capabilities.Approvals` is `No`: an answer cannot change what the sandbox allows). The OpenCode fixture asks for a background shell command through `session/request_permission`, as the installed OpenCode does, and runs it only after an allow.
- **A, a process that outlives the service.** The Claude Code fake (and any runtime process) can outlive a killed service. The matrix therefore restarts the service first and then requires the old processes to be gone: that is the recovery guarantee of ticket 131. A failure there is a product finding, not a fixture problem. Every process the fixtures named is also ended at the end of the test, and the Claude fake's hold is bounded (120 s) so none lingers.
- **A, after the restart.** OpenCode's fixture has no `session/resume`, so the retry opens a new session with excerpts; the matrix matches prompts by the task they contain.

## Existing tests the matrix reuses

| Flow | Existing tests |
|---|---|
| Start and follow-up | `TestCopilotWorkersRunThroughCLIAndMCP`, `TestInstalledClaudeCodeAndCodexWritingWorkersUseIndependentCheckouts`, `TestCodexAndOpenCodeWritingWorkersUseIndependentCheckouts`, `TestOpenCodeWritingFollowUpAfterACompletedTurnRunsOnTheWorkersModel`, `TestWritingFollowUpRequiresItsOriginalCheckout` |
| Cancel | `TestCancelSelectedWorkerAndInspectPartialWorkFromTUI`, `TestCancelWriterWIPAcrossCLIAndMCP`, `TestCancelStartingWorkerFromCLI`, `TestCancelWhileAppServerWithholdsTurnStartAcknowledgement`, `TestOpenCodeFollowUpAfterACancelRunsInTheSameSession`, `TestOpenCodeCancelThatIsNotAnsweredEndsTheProcess`, `TestClaudeCodeWritingControlProtocol/CancelPendingApproval` |
| Crash and recovery | `TestCrashRestoresHistoryAndReceiptsWithoutReplayingWork`, `TestCrashRetainsPartialWorkerReply`, `TestCrashExpiresTheDisplayedApproval`, `TestCopilotWorkerRestoresItsSessionAfterAServiceCrash`, `TestOpenCodeRecoveryResumesTheOwnedNativeSession`, `TestServiceRestartKeepsModelAndLatestRequestAfterInterrupt` |
| Delivery (ADR 0010) | `TestDeliveryBundleHoldsThreeResultsUntilTheReceiverAcksIt` (receiver without ack), `TestDeliveryGivesTwoWaitsOfOneConversationTheSameBundleAndNoResultTwice` (two waits), `TestDeliveryBundleSurvivesAServiceRestartBetweenSendAndAck`, the `TestOlderClients…` tests (stale clients), `TestDeliverySurvivesRestartAndIncludesTheInterruptedRequest` |

The delivery tests use a Codex-scripted worker; the matrix repeats the interesting case, a result a crash interrupted, for every writing runtime.

## Gaps

- **Prompt dispatched, acknowledgement missing.** Only Codex (`TestCancelWhileAppServerWithholdsTurnStartAcknowledgement`, cancel only) has a fixture that takes the prompt and withholds the acknowledgement. No fixture does it for a crash. The matrix's B is the case before the runtime reads anything.
- **Git outcomes of the runtime's own commit.** The worker's commit is simulated by the test; a runtime's `git commit` through its own sandbox is covered by the runtimes' sandbox tests, not here.
