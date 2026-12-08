package sandbox

// EscapeRules returns SBPL rules for the OpenCode and Claude Code writing
// worker profiles, which otherwise allow everything but writes. Without
// them a worker command could have launchd start a program outside the
// sandbox: an app it built, opened through LaunchServices (`open`), a job
// submitted to launchd, or a script another app runs on an Apple Event. Such
// a program could write anywhere and would not be found among the worker's
// processes (ProcessMarker).
//
// The same holds for services that run the user's automations: Shortcuts
// (`shortcuts run`, through VoiceShortcuts and WorkflowKit's runner) and App
// Intents (linkd). Checked on macOS 27.0.1: with these denied, `shortcuts
// list` fails with "Couldn't communicate with a helper application" and
// `shortcuts run` fails before it looks the shortcut up.
//
// Preferences are written by cfprefsd, outside the sandbox, so a command
// could change another app's settings (a Terminal startup command, say);
// writing them is denied, reading still works. swift build and test, go test
// and xcodebuild build and test need no preference writes (checked on macOS
// 27.0.1 with Xcode's toolchain).
//
// They include ProcessRules.
func EscapeRules() string {
	return ProcessRules() + `(deny network-outbound (remote unix-socket))
(deny user-preference-write)
(deny lsopen)
(deny job-creation)
(deny appleevent-send)
(deny mach-lookup
  (global-name "com.apple.coreservices.launchservicesd")
  (global-name "com.apple.coreservices.quarantine-resolver")
  (global-name "com.apple.lsd.open")
  (global-name "com.apple.lsd.modifydb")
  (global-name "com.apple.siri.VoiceShortcuts.xpc")
  (global-name-regex #"^com\.apple\.shortcuts\.")
  (global-name-regex #"^com\.apple\.WorkflowKit\.")
  (global-name-regex #"^com\.apple\.linkd\."))
`
}

// ProcessRules returns SBPL rules that keep other processes' arguments and
// environment closed. The worker profiles of every role, the host sandbox
// and the Git broker include them.
// The kern.procargs2 sysctl returns another process's arguments and, for
// programs not made by Apple, its environment: Better Orchestrator's own,
// with the runtimes' API keys, for one. Only both rules together close it:
// the sysctl-read rule by name prefix (a sysctl-name filter does not match
// the numeric lookup) and process-info limited to the same sandbox; either
// alone does not (checked on macOS 27.0.1).
func ProcessRules() string {
	return `(deny sysctl-read (sysctl-name-prefix "kern.procargs"))
(deny process-info*)
(allow process-info* (target same-sandbox))
`
}

// WritingRuntimeRules returns the rules for the process of a writing OpenCode
// or Claude Code runtime: EscapeRules, then one exception. macOS resolves host
// names through the mDNSResponder socket, so without it the runtime cannot
// reach its model provider. The exception must follow the Unix socket denial,
// because Seatbelt applies the last matching rule. The host sandbox and the
// Git broker do not get it: their commands have no network, and name lookups
// would be a channel out of them.
func WritingRuntimeRules() string {
	return EscapeRules() + `(allow network-outbound (literal "/private/var/run/mDNSResponder"))
`
}
