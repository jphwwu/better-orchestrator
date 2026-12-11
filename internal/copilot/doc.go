// Package copilot runs workers on GitHub's Copilot CLI over ACP
// (`copilot --acp`): one process per worker session, newline-delimited
// JSON-RPC 2.0 on its standard input and output, as measured with Copilot CLI
// 1.0.124-3 (the pin) on December 10, 2026.
//
// # The switch
//
// The runtime is complete for read-only workers but not released. A real
// Copilot process runs without an operating system sandbox until ticket 03
// adds Copilot's own (--sandbox), and a writer needs the Git rules of ticket
// 04. Until ticket 09 lifts it, a switch keeps the runtime out of every build
// of main: Enabled is false, so the service refuses the runtime wherever a
// start, a profile, a reviewer, a verifier or a restart names it, does not
// register the backend, and lists it in no tool, help page or doctor count.
// Only tests open the switch (gate.go): EnableForTest from a test binary, and
// the integration suite through an unexported string it sets with -ldflags
// when it builds its own CLI. Do not add an environment variable or a flag
// for it, and do not document the runtime for users before ticket 09.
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
// with session/load, once the worker's previous process is gone. A guard on
// a pipe of the service ends the process group when the service dies
// (process.go).
//
// # Home and records
//
// Every worker runs with its own COPILOT_HOME, Descriptor.RuntimeHome, which
// the service owns; the owner's ~/.copilot is never a worker's home. The
// home goes when the worker's stored sessions are deleted (SessionDeleter and
// SessionStore), so a removal that failed is retried by the next start.
//
// When a request is canceled, fails or is restarted, KeepRecord copies the
// session state files of the home into runtime-records, from an allow list
// that leaves out configuration, settings and anything named like a token.
// The copy is not sanitized: it holds the tool output of the session as
// Copilot wrote it, command output and file contents included.
//
// # Tests
//
// Tests never run a real Copilot CLI. The fake ACP server of copilottest
// replays the measured protocol; the fixtures it adds without a measured
// transcript are marked as assumed there, for ticket 09 to check.
package copilot
