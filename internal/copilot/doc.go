// Package copilot runs workers on GitHub's Copilot CLI over ACP
// (`copilot --acp`): one process per worker session, newline-delimited
// JSON-RPC 2.0 on its standard input and output, as measured with Copilot CLI
// 1.0.124-3 on December 10 and 1.0.125 (the pin) on December 14, 2026.
//
// # The switch
//
// The runtime is built for both roles but not released. Until ticket 09 lifts
// it, a switch keeps the runtime out of every build of main:
// Enabled is false, so the service refuses the runtime wherever a start, a
// profile, a reviewer, a verifier or a restart names it, does not register
// the backend, or includes it in the doctor count.
// Only tests open the switch (gate.go): EnableForTest from a test binary, and
// the integration suite through an unexported string it sets with -ldflags
// when it builds its own CLI. Do not add an environment variable or a flag
// for it. Options documented before ticket 09 identify the runtime as gated.
//
// # Writers
//
// docs/adr/0015 has the reasons. gitTool is the MCP server through which a
// writer's model reaches the Git broker (runGit); Session.run opens it for
// the request and closes it again (begin, end). The permission table answers
// every request. An answer to an approval could not change what the sandbox
// allows, so worker starts and restarts refuse the approval opt-in.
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
// # Imported MCP servers
//
// Measured with Copilot CLI 1.0.125: an imported stdio server honors cwd
// from mcp-config.json and otherwise starts in the session directory. It
// runs outside the sandbox and inherits the Copilot process environment.
// Better Orchestrator supplies a private cwd when the server has none.
//
// --allow-tool=server skips all permission requests for that server's
// tools, and --allow-tool=server(tool) skips requests for the named tool
// (measured). An unallowed call sends one permission request with kind
// "other", the bare tool name in title and its arguments in rawInput. It
// does not identify the server. The permission table refuses such a
// request. Only the launch arguments allow imported tools.
//
// Copilot opens a session before the servers connect and continues when a
// server fails to start (measured). Before the first ACP prompt, the
// service gives installed servers up to ten seconds to report connected,
// failed or needs-auth. A server with no final report still shows pending.
// The Git tool keeps its own required connection check, because a writer
// needs it to commit.
//
// # Questions, cancel, Send now and restart
//
// The client advertises ACP form elicitation with interactive false unless
// the worker has no_questions. The form becomes a worker question through
// the service's QuestionObserver. Accept returns content typed by the schema
// and decline lets Copilot continue. Unsupported forms and forms received
// with no_questions are recorded as declined. The service persists questions
// with the request, keeps them pending while Copilot waits, and expires
// unanswered ones when the request ends or is recovered after a restart.
// The ACP adapter adds no form or answer content to the service log.
//
// A worker keeps its session across a cancel: the request sends
// cancel to each open form before session/cancel, then waits up to
// cancelAnswerLimit for Copilot to answer its open prompts (request.go).
// Everything until then belongs to the canceled request, since Copilot's
// notifications carry no turn ID. The process ends after a canceled or failed
// request. The next request can restore the session. Whoever ends a process
// reads what it still sent
// (endProcess), since a credit cap can be in it. Send now
// writes a further session/prompt into the running request and counts it as
// taken by the user.message with its text (send_now.go); the request ends only
// once Copilot answered every prompt it wrote. After a service restart the
// next open restores the stored session with session/load, for a read-only
// worker also after a cancel Copilot did not answer.
//
// Every command runs in a process group of its own and can outlive Copilot.
// commands.go finds them by their sandbox and ends them when a writer's
// request ends (EndWorkerProcesses), when Copilot ends (connection.finish) and,
// after the service died, before the home is used again (endPreviousProcess).
// What finds them, the temporary directory and the note in the home, stays
// until they are known to have ended. Every open first waits for the home's
// previous process to end and fails while it runs. A guard on a pipe of the
// service ends Copilot when the service dies, and leaves the rest to the next
// start (process.go).
//
// # AI credits and model calls
//
// In 13 measured prompts on Copilot CLI 1.0.125, each call sent
// model.call_start and model.call_finished. One session.usage_checkpoint
// followed the final model.call_finished, about 2 ms later, also in a prompt
// with five calls. Next came assistant.idle, session.idle and the answer to
// session/prompt. Subagent calls carry agentId. Whether a subagent sends
// a checkpoint of its own is unmeasured.
//
// The measured totalNanoAiu is cumulative, also after session/load. The
// service subtracts the starting counter for the whole request, including
// prompts sent now, and commits the counter and measurement together. A
// lower first counter after load starts at zero. An open call of any agent
// leaves the counter uncertain until a checkpoint after the call closes.
// A checkpoint during that gap can update the partial count. The previous
// request can take a late checkpoint until the next model call opens.
// Checkpoints replayed during session/load are ignored.
//
// Copilot CLI 1.0.125 omitted aiCreditsStatus in every measurement. An
// absent status means exact when there is a count. The documented partial
// and unavailable statuses are exercised with assumed fixtures. Legacy
// premium request counts contribute no cost.
//
// A configured cap passes --max-ai-credits=N to each worker process and
// counts per session. The order of the ai_credit_soft_cap_exhausted error,
// checkpoint and answer at the cap is unmeasured. An error that arrives
// during the request fails it. A late error still records exhaustion of
// the worker. A prompt refused after the cap sends only the Info notice
// and an end_turn answer, with no model call, checkpoint or session.error
// (measured). Once the service knows the worker reached its cap, further
// requests fail before Copilot starts, including after a service restart.
//
// The main agent's model.call_start and model.call_finished events drive the
// open call age. They reach the same silence clock as the rest of the events.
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
// The export masks recognized imported MCP credentials. It can still hold
// command output and file contents that Copilot wrote to the session.
//
// # Tests
//
// Tests run no real Copilot CLI, except those of sandbox_real_test.go,
// writer_real_test.go and internal/core/copilot_real_test.go, which are skipped
// unless BETTER_ORCHESTRATOR_TEST_REAL_COPILOT is 1. They check the sandbox from
// outside and a writer across a cancel and a restart, need a signed-in Copilot
// and cost about four AI credits. The fake ACP server of copilottest
// replays the measured protocol; the fixtures it adds without a measured
// transcript are marked as assumed there, for ticket 09 to check.
package copilot
