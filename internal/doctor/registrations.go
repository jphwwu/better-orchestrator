package doctor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

const serverName = "better-orchestrator"

// registration is one MCP server entry of a client.
type registration struct {
	where   string
	scope   string
	command string
	args    []string
	// disabled is set when the client's config switches the server off.
	disabled bool
}

// copilotLimits is said on every Copilot CLI line: it is no recognized
// conversation, so it gets no owned workers and no delivery bundles.
const copilotLimits = "Copilot CLI cannot own workers or use wait --any, because it is not a recognized conversation"

// registrations holds what each client's config says about this server.
type registrations struct {
	claude, codex, copilot []registration
	// copilotUnreadable is set when mcp-config.json exists but cannot be read.
	copilotUnreadable bool
}

func readRegistrations(env Environment) registrations {
	copilot, unreadable := copilotRegistrations(env)

	return registrations{claude: claudeRegistrations(env), codex: codexRegistrations(env), copilot: copilot, copilotUnreadable: unreadable}
}

// harnesses names the registered clients by buildinfo harness ID.
func (r registrations) harnesses() []string {
	var ids []string
	if len(r.claude) > 0 {
		ids = append(ids, buildinfo.HarnessClaudeCode)
	}
	if len(r.codex) > 0 {
		ids = append(ids, buildinfo.HarnessCodex)
	}
	if len(r.copilot) > 0 {
		ids = append(ids, buildinfo.HarnessCopilot)
	}

	return ids
}

// RegisteredHarnesses names the clients that have a registration of this
// server, as buildinfo harness IDs. It only reads.
func RegisteredHarnesses(env Environment) []string {
	return readRegistrations(env).harnesses()
}

func checkRegistrations(env Environment, own string, found registrations) []Check {
	anyRegistered := len(found.harnesses()) > 0

	var checks []Check
	checks = append(checks, registrationChecks(env, own, "Claude Code", found.claude, anyRegistered, claudeFix, "")...)
	checks = append(checks, registrationChecks(env, own, "Codex", found.codex, anyRegistered, codexFix, "")...)
	if found.copilotUnreadable {
		checks = append(checks, Check{ID: "copilot-cli-mcp", Status: Note, Fix: copilotFix(own, nil),
			Summary: "Copilot CLI MCP registration: mcp-config.json cannot be read; " + copilotLimits})
	} else {
		checks = append(checks, registrationChecks(env, own, "Copilot CLI", found.copilot, anyRegistered, copilotFix, copilotLimits)...)
	}

	return checks
}

func copilotFix(own string, found *registration) string {
	add := "copilot mcp add " + serverName + " -- " + shellQuote(own) + " mcp --shared"
	if found == nil {
		return add
	}

	return "copilot mcp remove " + serverName + " && " + add
}

// ClaudeSharedRegistration gives the shell command for a new shared registration.
func ClaudeSharedRegistration(executable, scope string) string {
	return "claude mcp add --scope " + scope + " " + serverName + " -- " + shellQuote(executable) + " mcp --shared"
}

// claudeFix gives the commands to replace a broken registration or add a
// missing one at user scope.
func claudeFix(own string, found *registration) string {
	if found == nil {
		return ClaudeSharedRegistration(own, "user")
	}

	return "claude mcp remove --scope " + found.scope + " " + serverName + " && " + ClaudeSharedRegistration(own, found.scope)
}

func codexFix(own string, found *registration) string {
	add := "codex mcp add " + serverName + " -- " + shellQuote(own) + " mcp --shared"
	if found == nil {
		return add
	}

	return "codex mcp remove " + serverName + " && " + add
}

func registrationChecks(
	env Environment, own, client string, found []registration, anyRegistered bool,
	fix func(string, *registration) string, limits string,
) []Check {
	// A client with limits cannot coordinate alone, so a missing or broken
	// registration of it is a note, never a failure.
	optional := limits != ""
	suffix := ""
	if optional {
		suffix = "; " + limits
	}
	id := strings.ToLower(strings.ReplaceAll(client, " ", "-")) + "-mcp"
	if len(found) == 0 {
		status := Note
		if !anyRegistered && !optional {
			// A coordinating agent needs one registration; with none, say so.
			status = Fail
		}

		return []Check{{ID: id, Status: status, Summary: client + " MCP registration: none found" + suffix, Fix: fix(own, nil)}}
	}

	var checks []Check
	for _, entry := range found {
		check := Check{ID: id + "-" + entry.scope, Status: OK, Summary: fmt.Sprintf("%s MCP registration (%s): %s mcp --shared", client, entry.where, entry.command) + suffix}
		if entry.disabled {
			check.Status = Note
			check.Summary = fmt.Sprintf("%s MCP registration (%s): disabled (enabled = false)", client, entry.where) + suffix
		} else if problem := entry.problem(env, own); problem != "" {
			check.Status = Fail
			if optional {
				check.Status = Note
			}
			check.Summary = fmt.Sprintf("%s MCP registration (%s): %s", client, entry.where, problem) + suffix
			check.Fix = fix(own, &entry)
		}
		checks = append(checks, check)
	}

	return checks
}

// problem names what is wrong with the registration, or returns "".
func (r registration) problem(env Environment, own string) string {
	if r.command == "" {
		return "no command"
	}
	resolved := r.command
	if !filepath.IsAbs(r.command) {
		path, err := env.LookPath(r.command)
		if err != nil {
			return "command " + r.command + " is not on PATH"
		}
		resolved = path
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "command " + resolved + " does not exist"
	}
	if info.IsDir() {
		return "command " + resolved + " is a directory"
	}
	if ownInfo, err := os.Stat(own); err == nil && !os.SameFile(info, ownInfo) {
		// A copy of this build counts as this binary, as for the service.
		if same, err := sameContent(resolved, own); err != nil || !same {
			return "command " + resolved + " is another build than this binary (" + own + ")"
		}
	}
	if !slices.Contains(r.args, "mcp") || !slices.Contains(r.args, "--shared") {
		return "arguments are [" + strings.Join(r.args, " ") + "], expected mcp --shared"
	}

	return ""
}

type claudeServer struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

func (s claudeServer) registration(where, scope string) registration {
	return registration{where: where, scope: scope, command: s.Command, args: s.Args}
}

// claudeRegistrations reads the user and local scopes of Claude Code's own
// config file and the project's .mcp.json. It never runs claude.
func claudeRegistrations(env Environment) []registration {
	var found []registration

	dir := env.Home
	if configured := env.Getenv("CLAUDE_CONFIG_DIR"); configured != "" {
		dir = configured
	}
	var config struct {
		Servers  map[string]claudeServer `json:"mcpServers"`
		Projects map[string]struct {
			Servers map[string]claudeServer `json:"mcpServers"`
		} `json:"projects"`
	}
	if readJSON(filepath.Join(dir, ".claude.json"), &config) {
		if server, ok := config.Servers[serverName]; ok {
			found = append(found, server.registration("user scope", "user"))
		}
		if server, ok := config.Projects[env.WorkDir].Servers[serverName]; ok {
			found = append(found, server.registration("local scope", "local"))
		}
	}

	var project struct {
		Servers map[string]claudeServer `json:"mcpServers"`
	}
	if env.WorkDir != "" && readJSON(filepath.Join(env.WorkDir, ".mcp.json"), &project) {
		if server, ok := project.Servers[serverName]; ok {
			found = append(found, server.registration("project .mcp.json", "project"))
		}
	}

	return found
}

// copilotRegistrations reads only the better-orchestrator entry of Copilot
// CLI's mcp-config.json. The other entries may hold tokens, so they are never
// kept, and a file that cannot be parsed is reported without its content.
func copilotRegistrations(env Environment) (found []registration, unreadable bool) {
	path := filepath.Join(env.Home, ".copilot", "mcp-config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, !os.IsNotExist(err)
	}

	var config struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(data, &config) != nil {
		return nil, true
	}
	raw, ok := config.Servers[serverName]
	if !ok {
		return nil, false
	}
	var server claudeServer
	if json.Unmarshal(raw, &server) != nil {
		return nil, true
	}

	return []registration{server.registration(path, "user")}, false
}

func readJSON(path string, into any) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}

	return json.Unmarshal(data, into) == nil
}

// codexRegistrations reads [mcp_servers.better-orchestrator] from Codex's
// config.toml. It handles the plain string and array values that `codex mcp
// add` writes; it is not a TOML parser.
func codexRegistrations(env Environment) []registration {
	dir := filepath.Join(env.Home, ".codex")
	if configured := env.Getenv("CODEX_HOME"); configured != "" {
		dir = configured
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		return nil
	}

	var entry registration
	inTable, found := false, false
	lines := strings.Split(string(data), "\n")
	for i := 0; i < len(lines); i++ {
		line := stripComment(strings.TrimSpace(lines[i]))
		if strings.HasPrefix(line, "[") {
			header := strings.Trim(line, "[] ")
			inTable = header == "mcp_servers."+serverName || header == `mcp_servers."`+serverName+`"`
			found = found || inTable
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !inTable || !ok {
			continue
		}
		value = stripComment(strings.TrimSpace(value))
		for strings.HasPrefix(value, "[") && !strings.Contains(value, "]") && i+1 < len(lines) {
			i++
			value += stripComment(strings.TrimSpace(lines[i]))
		}
		switch strings.TrimSpace(key) {
		case "command":
			entry.command = tomlString(value)
		case "args":
			entry.args = tomlStrings(value)
		case "enabled":
			entry.disabled = value == "false"
		}
	}
	if !found {
		return nil
	}
	entry.where, entry.scope = filepath.Join(dir, "config.toml"), "user"

	return []registration{entry}
}

// stripComment removes a trailing # comment that is not inside a quoted string.
func stripComment(line string) string {
	var quote rune
	for i, char := range line {
		switch {
		case quote != 0:
			if char == quote {
				quote = 0
			}
		case char == '"' || char == '\x27':
			quote = char
		case char == '#':
			return strings.TrimSpace(line[:i])
		}
	}

	return line
}

func tomlString(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
		return value[1 : len(value)-1]
	}

	return value
}

func tomlStrings(value string) []string {
	value = strings.TrimSpace(strings.Trim(strings.TrimSpace(value), "[]"))
	var out []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, tomlString(item))
		}
	}

	return out
}

func shellQuote(path string) string {
	if !strings.ContainsAny(path, " \t'\"$\\`") {
		return path
	}

	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
