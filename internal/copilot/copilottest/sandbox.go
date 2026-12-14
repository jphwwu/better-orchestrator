package copilottest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// PolicyCommand is the slash command Copilot answers itself with the sandbox
// policy it applies. The fake logs it like every prompt.
const PolicyCommand = "/sandbox policy"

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

// policyReport is the answer to PolicyCommand in the measured layout, without
// the sections the runtime does not read.
func (s *server) policyReport() string {
	sandbox := s.sandbox.Sandbox
	on := func(value *bool) bool { return value == nil || *value }
	say := func(value bool, yes, no string) string {
		if value {
			return yes
		}
		return no
	}
	checkout, _ := os.Getwd()
	if resolved, err := filepath.EvalSymlinks(checkout); err == nil {
		checkout = resolved
	}

	var report strings.Builder
	section := func(name string) { fmt.Fprintf(&report, "\x1b[1m%s:\x1b[22m\n", name) }
	list := func(access string, paths []string) {
		if len(paths) == 0 {
			return
		}
		fmt.Fprintf(&report, "  %s paths (%d):\n", access, len(paths))
		for _, path := range paths {
			fmt.Fprintf(&report, "    %s\n", path)
		}
	}
	fmt.Fprintf(&report, "Effective sandbox policy for %s\n  Execution OS: macOS\n\n", checkout)
	files := sandbox.UserPolicy.Filesystem
	section("Effective configured paths")
	list("Read-only", files.ReadonlyPaths)
	temp := strings.TrimSuffix(os.Getenv("TMPDIR"), "/")
	// Measured: the temporary directory shows under System only.
	list("Read-write", slices.DeleteFunc(slices.Clone(files.ReadwritePaths), func(path string) bool { return path == temp }))
	list("Denied", append(files.DeniedPaths, filepath.Join(checkout, ".claude", "settings.json")))
	report.WriteString("\n")
	section("System")
	list("Read-only", []string{"/bin", "/System", "/usr/bin"})
	list("Read-write", []string{temp})
	report.WriteString("\n")
	if on(sandbox.AddCurrentWorkingDirectory) {
		section("Working directory")
		list("Read-write", []string{checkout})
		report.WriteString("\n")
	}
	section("Dev tools")
	if on(sandbox.AllowDevToolAccess) {
		report.WriteString("  Tools detected in this directory: (none)\n\n")
	} else {
		report.WriteString("  Not granted.\n\n")
	}
	network := sandbox.UserPolicy.Network
	section("Network")
	fmt.Fprintf(&report, "  Outbound: %s\n", say(network.AllowOutbound, "allowed", "blocked"))
	fmt.Fprintf(&report, "  Local network: %s\n\n", say(network.AllowLocalNetwork, "allowed", "blocked"))
	section("Capabilities")
	fmt.Fprintf(&report, "  Allow sandbox bypass: %s\n", say(sandbox.AllowBypass, "yes", "no"))
	fmt.Fprintf(&report, "  Authenticate git (sandbox setting): %s\n", say(on(sandbox.Auth.Git), "on", "off"))
	fmt.Fprintf(&report, "  Authenticate gh (sandbox setting): %s\n", say(on(sandbox.Auth.GH), "on", "off"))
	fmt.Fprintf(&report, "  Allow keychain access: %s\n", say(sandbox.UserPolicy.Seatbelt.KeychainAccess, "on", "off"))
	return report.String()
}

// answerPolicy answers PolicyCommand. Copilot sends no session events for it
// and stores nothing (measured).
func (s *server) answerPolicy(id json.RawMessage) error {
	if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": s.policyReport()}}); err != nil {
		return err
	}
	return s.result(id, packet{"stopReason": "end_turn"})
}

// readFile asks for access to a path outside the checkout as Copilot does
// before a built-in read and before a command that names the path (measured),
// and reports whether it was allowed.
func (s *server) readFile(id json.RawMessage, path string) error {
	s.nextID++
	if err := s.send(packet{"id": s.nextID, "method": "session/request_permission", "params": packet{
		"sessionId": s.sessionID,
		"toolCall": packet{"toolCallId": "tool-read", "title": "Access paths outside trusted directories", "kind": "read", "status": "pending",
			"rawInput": packet{"path": path}, "locations": []packet{{"path": path}}},
		"options": permissionOptions(),
	}}); err != nil {
		return err
	}
	allowed, err := s.awaitPermission()
	if err != nil {
		return err
	}
	text := "Info: Operation cancelled by user"
	if allowed {
		text = "Read " + path
	}
	if err := s.update(packet{"sessionUpdate": "agent_message_chunk", "content": packet{"type": "text", "text": text}}); err != nil {
		return err
	}
	return s.finish(id, "end_turn")
}
