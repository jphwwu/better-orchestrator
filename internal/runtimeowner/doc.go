package runtimeowner

// Evidence of absence, by runtime. Absence of a process is proved only by:
//
//   - a different boot than the record's;
//   - a process group without a live member, or whose leader started at another
//     time than recorded (the kernel does not reuse a group's number while it
//     has a member), and
//   - a sandbox search (sandbox.ProcessMarker) that finds and ends nothing, for
//     directories that are the attempt's own (device and inode, canonical path).
//
// Unknown, which holds the worktree: unreadable or foreign records, a running
// foreign service, an unsaved identity, a leaderless group (never signaled by
// number), failed probes, replaced or linked marker directories, and for Codex a
// command that may have run outside the sandbox.
//
// Paths per runtime. Start: Begin saves the record before the first process runs
// in the sandbox (Claude Code before "--version", and again with its own gated
// record for every command it launches, Codex before the App Server,
// OpenCode before its version check, Copilot before its process); Start gates the
// runtime process of Codex, OpenCode and Copilot until the record names it.
// Turn: nothing changes except Codex's SetOutside before an allowed command
// outside the sandbox. Stop: ProcessEvidence calls ReleaseIfEnded after Close
// and a confirmed EndWorkerProcesses; it removes the record only if the group
// and the sandbox show nothing running, whatever the earlier sweep spared.
// Copilot additionally keeps its own note (copilot-process.pid), checked first.
// A writer's check is recorded the same way, as runtime "check": the service
// saves its sandbox before the first command and releases it after the last.
