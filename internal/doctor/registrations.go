package doctor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func checkRegistrations(env Environment, own string) []Check {
	claude := claudeRegistrations(env)
	codex := codexRegistrations(env)
	anyRegistered := len(claude)+len(codex) > 0

	var checks []Check
	checks = append(checks, registrationChecks(env, own, "Claude Code", claude, anyRegistered, claudeFix)...)
	checks = append(checks, registrationChecks(env, own, "Codex", codex, anyRegistered, codexFix)...)

	return checks
}

// claudeFix returns the commands that replace a broken registration, or add a
// missing one. The scope of a new registration is user.
func claudeFix(own string, found *registration) string {
	add := func(scope string) string {
		return "claude mcp add --scope " + scope + " " + serverName + " -- " + shellQuote(own) + " mcp --shared"
	}
	if found == nil {
		return add("user")
	}

	return "claude mcp remove --scope " + found.scope + " " + serverName + " && " + add(found.scope)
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
	fix func(string, *registration) string,
) []Check {
	id := strings.ToLower(strings.ReplaceAll(client, " ", "-")) + "-mcp"
	if len(found) == 0 {
		status := Note
		if !anyRegistered {
			// A coordinating agent needs one registration; with none, say so.
			status = Fail
		}

		return []Check{{ID: id, Status: status, Summary: client + " MCP registration: none found", Fix: fix(own, nil)}}
	}

	var checks []Check
	for _, entry := range found {
		check := Check{ID: id + "-" + entry.scope, Status: OK, Summary: fmt.Sprintf("%s MCP registration (%s): %s mcp --shared", client, entry.where, entry.command)}
		if entry.disabled {
			check.Status = Note
			check.Summary = fmt.Sprintf("%s MCP registration (%s): disabled (enabled = false)", client, entry.where)
		} else if problem := entry.problem(env, own); problem != "" {
			check.Status = Fail
			check.Summary = fmt.Sprintf("%s MCP registration (%s): %s", client, entry.where, problem)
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
