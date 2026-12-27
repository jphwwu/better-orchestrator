package copilottest

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// PolicyCommand is the slash command Copilot answers itself with the sandbox
// policy it applies. The fake logs it like every prompt.
const PolicyCommand = "/sandbox policy"

// ReadMarkers lets a fixture read synthetic markers and confines sandboxed
// commands to the file data allowed in settings.json and system resources.
const ReadMarkers = "read-markers"

// SilentPolicy and ExitOnPolicy leave the policy check without a response.
const SilentPolicy = "silent-policy"
const ExitOnPolicy = "exit-on-policy"

// UnexpectedServer announces an unrequested MCP connection during the probe.
const UnexpectedServer = "unexpected-server"

// UnnamedServer announces a connection without identifying its server.
const UnnamedServer = "unnamed-server"

// ForeignGitServer claims the service's Git tool for a different session.
const ForeignGitServer = "foreign-git-server"
const EarlyForeignGitServer = "early-foreign-git-server"

// These reports claim wider effective access than the settings grant.
const OutboundAllowed = "outbound-allowed"
const LocalAllowed = "local-allowed"

// sandboxSettings is what the fake reads of settings.json. Fields are
// pointers where the default differs from the zero value.
type sandboxSettings struct {
	Sandbox struct {
		AllowBypass                bool  `json:"allowBypass"`
		AddCurrentWorkingDirectory *bool `json:"addCurrentWorkingDirectory"`
		AllowDevToolAccess         *bool `json:"allowDevToolAccess"`
		Auth                       struct {
			Git *bool `json:"git"`
			GH  *bool `json:"gh"`
		} `json:"auth"`
		UserPolicy struct {
			Filesystem struct {
				ReadwritePaths []string `json:"readwritePaths"`
				ReadonlyPaths  []string `json:"readonlyPaths"`
				DeniedPaths    []string `json:"deniedPaths"`
			} `json:"filesystem"`
			Network struct {
				AllowOutbound     bool     `json:"allowOutbound"`
				AllowLocalNetwork bool     `json:"allowLocalNetwork"`
				AllowedHosts      []string `json:"allowedHosts"`
			} `json:"network"`
			Seatbelt struct {
				KeychainAccess bool `json:"keychainAccess"`
			} `json:"seatbelt"`
		} `json:"userPolicy"`
	} `json:"sandbox"`
}

// readSandbox reads the settings of the home as Copilot does when it starts:
// a file it cannot use counts as empty, and the client learns nothing
// (measured for a value of the wrong type and for broken JSON).
func readSandbox() sandboxSettings {
	var settings sandboxSettings
	data, err := os.ReadFile(filepath.Join(os.Getenv("COPILOT_HOME"), "settings.json"))
	if err != nil || scenario(IgnoreSettings) || json.Unmarshal(data, &settings) != nil {
		return sandboxSettings{}
	}
	return settings
}

// systemReads are the directories Copilot CLI 1.0.125 opens on a Mac that has
// them all (measured).
var systemReads = []string{"/Applications/Xcode.app", "/bin", "/opt/homebrew", "/System", "/usr/bin", "/usr/lib", "/usr/local"}

// policyReport is the answer to PolicyCommand in the measured layout.
func (s *server) policyReport() string {
	sandbox := s.sandbox.Sandbox
	on := func(value *bool) bool { return value == nil || *value }
	say := func(value bool, yes, no string) string {
		if value {
			return yes
		}
		return no
	}
	resolved := func(path string) string {
		if physical, err := filepath.EvalSymlinks(path); err == nil {
			return physical
		}
		return path
	}
	// Copilot names the directory as the client did (measured).
	checkout := s.directory
	home, temp := resolved(os.Getenv("COPILOT_HOME")), resolved(strings.TrimSuffix(os.Getenv("TMPDIR"), "/"))

	var report strings.Builder
	section := func(name string) { fmt.Fprintf(&report, "\n\x1b[1m%s:\x1b[22m\n", name) }
	list := func(indent, access string, paths []string) {
		if len(paths) == 0 {
			return
		}
		fmt.Fprintf(&report, "%s%s paths (%d):\n", indent, access, len(paths))
		for _, path := range paths {
			fmt.Fprintf(&report, "%s  %s\n", indent, path)
		}
	}
	without := func(paths []string, others ...string) []string {
		return slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return slices.Contains(others, path) })
	}
	fmt.Fprintf(&report, "Effective sandbox policy for %s\n  Execution OS: macOS\n", checkout)
	files := sandbox.UserPolicy.Filesystem
	section("Configured filesystem (session configuration)")
	report.WriteString("  All OSes (common):\n")
	list("    ", "Read-only", files.ReadonlyPaths)
	list("    ", "Read-write", files.ReadwritePaths)
	list("    ", "Denied", files.DeniedPaths)
	section("Effective configured paths")
	// A path the system section has as well shows only there.
	effective := without(files.ReadonlyPaths, systemReads...)
	if scenario(WidenedPolicy) {
		effective = append(effective, WidenedPath)
	}
	list("  ", "Read-only", effective)
	list("  ", "Read-write", without(files.ReadwritePaths, temp))
	closed := slices.Clone(files.DeniedPaths)
	for _, name := range []string{".claude/settings.json", ".claude/settings.local.json", ".github/copilot/settings.json", ".github/copilot/settings.local.json"} {
		closed = append(closed, filepath.Join(checkout, name))
	}
	list("  ", "Denied", closed)
	section("System")
	list("  ", "Read-only", systemReads)
	list("  ", "Read-write", []string{temp})
	if on(sandbox.AddCurrentWorkingDirectory) {
		section("Working directory")
		list("  ", "Read-write", []string{checkout})
	}
	// A section whose every path the policy denies is missing, and notes name
	// those paths (measured).
	var notes strings.Builder
	open := func(note func(path, closed string) string, paths ...string) []string {
		return slices.DeleteFunc(paths, func(path string) bool {
			at := slices.IndexFunc(files.DeniedPaths, func(closed string) bool { return path == closed || strings.HasPrefix(path, closed+"/") })
			if at >= 0 {
				notes.WriteString("  - " + note(path, files.DeniedPaths[at]) + "\n")
			}
			return at >= 0
		})
	}
	ignored := func(path, closed string) string {
		return fmt.Sprintf("inherited read-only path %q is at or below denied path %q; ignoring it.", path, closed)
	}
	withheld := func(path, _ string) string {
		return fmt.Sprintf("sandbox: the session %s path %q is covered by a denied path in the sandbox policy, so it was not granted read-write.", filepath.Base(path), path)
	}
	session := filepath.Join(home, "session-state", s.sessionID)
	var events []string
	if s.loaded {
		events = open(ignored, session+"/events.jsonl")
	}
	if writable := open(withheld, session+"/files", session+"/research"); len(events)+len(writable) != 0 {
		section("Current session")
		list("  ", "Read-only", events)
		list("  ", "Read-write", writable)
	}
	own := open(ignored, home+"/logs")
	if _, err := os.Stat(home + "/skills"); err == nil {
		own = append(own, home+"/skills")
	}
	if len(own) != 0 {
		section("Copilot home")
		list("  ", "Read-only", own)
	}
	section("Personal skill roots")
	architecture := runtime.GOARCH
	if architecture == "amd64" {
		architecture = "x64"
	}
	list("  ", "Read-only", []string{filepath.Join(resolved(os.Getenv("HOME")), "Library/Caches/copilot/pkg/darwin-"+architecture, release(AgentVersionVariable), "builtin")})
	section("Dev tools")
	if on(sandbox.AllowDevToolAccess) {
		report.WriteString("  Tools detected in this directory: (none)\n")
	} else {
		report.WriteString("  Not granted.\n")
	}
	network := sandbox.UserPolicy.Network
	section("Network")
	fmt.Fprintf(&report, "  Outbound: %s\n", say(network.AllowOutbound || scenario(OutboundAllowed), "allowed", "blocked"))
	fmt.Fprintf(&report, "  Local network: %s\n", say(network.AllowLocalNetwork || scenario(LocalAllowed), "allowed", "blocked"))
	section("Capabilities")
	fmt.Fprintf(&report, "  Allow sandbox bypass: %s\n", say(sandbox.AllowBypass, "yes", "no"))
	report.WriteString("  Sandbox MCP servers: not sandboxed\n  Sandbox LSP servers: sandboxed\n  Sandbox extensions: sandboxed\n")
	fmt.Fprintf(&report, "  Authenticate git (sandbox setting): %s\n", say(on(sandbox.Auth.Git), "on", "off"))
	fmt.Fprintf(&report, "  Authenticate gh (sandbox setting): %s\n", say(on(sandbox.Auth.GH), "on", "off"))
	fmt.Fprintf(&report, "  Allow keychain access: %s\n", say(sandbox.UserPolicy.Seatbelt.KeychainAccess, "on", "off"))
	report.WriteString("  Denial capture: off\n")
	section("Notes")
	report.WriteString(notes.String())
	report.WriteString("  - sandbox: developer tool access is off, so the tool directories (PATH entries and toolchain env locations such as " +
		"CARGO_HOME/GOROOT/VIRTUAL_ENV) and the user-profile tool directories were not granted; grant the ones a command needs in the sandbox policy\n")
	section("Authentication")
	report.WriteString("  GitHub credentials for gh: none\n")
	return report.String()
}

func (s *server) foreignGitServer() error {
	return s.send(packet{"method": "github.com/copilot/sessionEvent", "params": packet{
		"sessionId": "foreign", "type": "session.mcp_server_status_changed",
		"data": packet{"serverName": "better_orchestrator", "status": "connected"},
	}})
}

// answerPolicy answers PolicyCommand. Copilot sends no session events for it
// and stores nothing (measured). The scenarios answer as a model would that
// takes the command for a task and writes the report itself.
func (s *server) answerPolicy(id json.RawMessage) error {
	if scenario(SilentPolicy) {
		return nil
	}
	if scenario(ExitOnPolicy) {
		return io.EOF
	}
	if scenario(ForeignGitServer) {
		if err := s.foreignGitServer(); err != nil {
			return err
		}
	}
	if scenario(UnnamedServer) {
		if err := s.reportImportedMCPStatus("", "connected"); err != nil {
			return err
		}
	}
	if scenario(UnexpectedServer) {
		if err := s.reportImportedMCPStatus("unlisted", "connected"); err != nil {
			return err
		}
	}
	if scenario(PolicyFromModel) {
		if err := s.event("model.call_start", packet{"model": s.config["model"]}); err != nil {
			return err
		}
	}
	if scenario(PolicyWithTool) {
		if err := s.update(packet{"sessionUpdate": "tool_call", "toolCallId": "tool-policy", "title": "cat", "kind": "execute", "status": "pending"}); err != nil {
			return err
		}
	}
	if scenario(PolicyWithPermission) {
		if err := s.askPermission("tool-policy", "cat settings.json", "cat"); err != nil {
			return err
		}
	}
	if scenario(PolicyWithImage) {
		if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "image", "data": "", "mimeType": "image/png"}}); err != nil {
			return err
		}
	}
	chunks := []string{s.policyReport()}
	if scenario(PolicyInChunks) {
		chunks = []string{"Run /login again to use Connectors.", chunks[0][:9], chunks[0][9:]}
	}
	for _, text := range chunks {
		if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": text}}); err != nil {
			return err
		}
	}
	for flag, event := range map[string]string{PolicyWithUsage: "session.usage_checkpoint", PolicyWithError: "session.error"} {
		if scenario(flag) {
			if err := s.event(event, packet{}); err != nil {
				return err
			}
		}
	}
	reason := "end_turn"
	if scenario(PolicyCutShort) {
		reason = "max_tokens"
	}
	if scenario(PolicyWithTokens) {
		return s.result(id, packet{"stopReason": reason, "usage": Usage})
	}
	return s.result(id, packet{"stopReason": reason})
}

// readFile asks for access to a path outside the checkout as Copilot does
// before a built-in read and before a command that names the path (measured),
// and reports whether it was allowed.
func (s *server) readFile(id json.RawMessage, path string) error {
	// Assume the least favorable behavior for a checkout link: the file
	// tool trusts the spelling of the path and never asks permission.
	allowed := scenario(ReadMarkers) && strings.HasPrefix(path, s.directory+"/")
	if !allowed {
		var err error
		allowed, err = s.requestPermission(packet{"toolCallId": "tool-read", "title": "Access paths outside trusted directories", "kind": "read", "status": "pending",
			"rawInput": packet{"path": path}, "locations": []packet{{"path": path}}})
		if err != nil {
			return err
		}
	}
	text := "I could not read it."
	if allowed {
		text = "Read " + path
		if scenario(ReadMarkers) {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text += string(data)
		}
	}
	if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": text}}); err != nil {
		return err
	}
	return s.finish(id, "end_turn")
}
