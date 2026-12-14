// Package copilot runs workers on GitHub's Copilot CLI over ACP
// (`copilot --acp`): one process per worker session, newline-delimited
// JSON-RPC 2.0 on its standard input and output, as measured with Copilot CLI
// 1.0.124-3 on December 10 and 1.0.125 (the pin) on December 14, 2026.
//
// # The switch
//
// The runtime is complete for read-only workers but not released. Until
// ticket 09 lifts it, a switch keeps the runtime out of every build of main:
// Enabled is false, so the service refuses the runtime wherever a start, a
// profile, a reviewer, a verifier or a restart names it, does not register
// the backend, or includes it in the doctor count.
// Only tests open the switch (gate.go): EnableForTest from a test binary, and
// the integration suite through an unexported string it sets with -ldflags
// when it builds its own CLI. Do not add an environment variable or a flag
// for it. Options documented before ticket 09 identify the runtime as gated.
//
// Writers have a second switch, ErrWriters. Their sandbox, Git tool and
// permission table are built; cancel, WIP commits, the end of their other
// processes, restarts and instructions are the second step of ticket 04. Only
// EnableWritersForTest opens it.
//
// # Writers
//
// docs/adr/0015 has the reasons. gitTool is the MCP server through which a
// writer's model reaches the Git broker (runGit); Session.run opens it for
// the request and closes it again (begin). decidePermission answers every
// permission request, by the form of the request and the policy, and
// answerPermission refuses with a JSON-RPC error, which keeps the turn going.
// steps.go turns refusals, rules of --deny-tool and Git results into the
// request's steps. checkWorktreeParent and prepareAgentSettings refuse a
// worktree the sandbox could not protect; the service makes it fit
// (worker.ClosedWorktreeParent).
//
// # Sandbox
//
// Every process starts with --sandbox and a settings.json that open writes
// into its home (docs/adr/0015). sandboxPolicy decides what commands reach,
// from paths gatherPolicyInputs resolved; it is a pure function and covers
// both roles. Copilot drops settings it cannot use without telling its
// client, so verifySandbox asks each usable session for the policy it applies,
// before any task prompt, and the open fails when the answer
// differs or anything but Copilot itself gave it. Commands inherit the
// process's environment, so workerEnvironment lists what a worker gets: no
// token, which is why SignedIn counts a stored login only. The answer is
// text for people: check its layout, and run the tests of sandbox_real_test.go
// and writer_real_test.go, whenever the pin changes.
//
// # Cancel, Send now and restart
//
// A read-only worker keeps its session across a cancel: the request sends
// session/cancel and waits up to cancelAnswerLimit for Copilot to answer its
// open prompts (request.go); everything until then belongs to the canceled
// request, since Copilot's notifications carry no turn ID. Send now writes a
// further session/prompt into the running request and counts it as taken by
// the user.message with its text (send_now.go); the request ends only once
// Copilot answered every prompt it wrote. After a service restart, or a
// cancel Copilot did not answer, the next open restores the stored session
// with session/load. Every open first waits for the home's previous process
// to end and fails while it runs. A guard on a pipe of the service ends the
// process group when the service dies (process.go).
//
// # AI credits and model calls
//
// The measured session.usage_checkpoint totalNanoAiu is cumulative, also
// after session/load. credits.go subtracts the starting counter for the
// whole request, including prompts sent now. The service commits the
// checkpoint and the request's measurement in one history write. A lower
// first counter after load is treated as a reset. A missing baseline or an
// uncheckpointed model call leaves an unknown share of the cumulative
// counter. The earlier request can still take a late checkpoint until the
// next model call opens. Checkpoints replayed during session/load are ignored.
//
// Copilot CLI 1.0.125 omitted aiCreditsStatus in every measurement. An
// absent status means exact when there is a count. The documented partial
// and unavailable statuses are exercised with assumed fixtures. Legacy
// premium request counts contribute no cost.
//
// A configured cap passes --max-ai-credits=N to every worker process. The
// ai_credit_soft_cap_exhausted session error fails the request even though
// the prompt answers end_turn. The service records exhaustion against the
// session ID. An exhausted session can be loaded to confirm its identity,
// but sends neither a sandbox policy prompt nor a task prompt.
//
// The outer model.call_start and model.call_finished events drive the open
// call age. They reach the same silence clock as the rest of the events.
//
// # Home and records
//
// Every worker runs with its own COPILOT_HOME, Descriptor.RuntimeHome, which
// the service owns; the owner's ~/.copilot is never a worker's home. The
// home goes when the worker's stored sessions are deleted (SessionDeleter and
// SessionStore), so a removal that failed is retried by the next start. It
// stays while the process group noted in it runs (processRecord). An open
// that fails removes the home only if it created it.
//
// When a request is canceled, fails or is restarted, KeepRecord copies the
// session state files of the home into runtime-records, from an allow list
// that leaves out configuration, settings and anything named like a token.
// The copy is not sanitized: it holds the tool output of the session as
// Copilot wrote it, command output and file contents included.
//
// # Tests
//
// Tests run no real Copilot CLI, except those of sandbox_real_test.go and
// writer_real_test.go, which are skipped unless
// BETTER_ORCHESTRATOR_TEST_REAL_COPILOT is 1. They check the sandbox from
// outside, need a signed-in Copilot and cost about three AI credits. The fake ACP server of copilottest
// replays the measured protocol; the fixtures it adds without a measured
// transcript are marked as assumed there, for ticket 09 to check.
package copilot
