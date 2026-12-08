package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

type runtimeProbe struct {
	id, name, envVar, defaultBinary string
	install, login                  string
	// signedIn runs the runtime's sign-in check, which never prompts, and
	// reports whether the user is signed in.
	signedIn func(ctx context.Context, env Environment, binary string) (ok bool, detail string)
}

func probes() []runtimeProbe {
	return []runtimeProbe{
		{
			id: "codex", name: "Codex", envVar: "BETTER_ORCHESTRATOR_CODEX", defaultBinary: "codex",
			install: "npm install -g @openai/codex", login: "codex login",
			signedIn: func(ctx context.Context, env Environment, binary string) (bool, string) {
				if _, err := env.Run(ctx, nil, binary, "login", "status"); err != nil {
					return false, "not signed in"
				}
				return true, "signed in"
			},
		},
		{
			id: "claude-code", name: "Claude Code", envVar: "BETTER_ORCHESTRATOR_CLAUDE", defaultBinary: "claude",
			install: "https://code.claude.com/docs/en/setup", login: "claude auth login",
			signedIn: func(ctx context.Context, env Environment, binary string) (bool, string) {
				output, _ := env.Run(ctx, nil, binary, "auth", "status", "--json")
				var status struct {
					LoggedIn bool `json:"loggedIn"`
				}
				if json.Unmarshal([]byte(output), &status) != nil || !status.LoggedIn {
					return false, "not signed in"
				}
				return true, "signed in"
			},
		},
		{
			id: "opencode", name: "OpenCode", envVar: "BETTER_ORCHESTRATOR_OPENCODE", defaultBinary: "opencode",
			install: "https://opencode.ai", login: "opencode auth login",
			signedIn: func(ctx context.Context, env Environment, binary string) (bool, string) {
				// An in-memory database keeps the probe from writing OpenCode's own.
				output, err := env.Run(ctx, []string{"OPENCODE_DB=:memory:"}, binary, "auth", "list", "--format", "json")
				var providers []json.RawMessage
				if err != nil || json.Unmarshal([]byte(output), &providers) != nil || len(providers) == 0 {
					return false, "no provider connected"
				}
				return true, fmt.Sprintf("%d provider(s) connected", len(providers))
			},
		},
	}
}

func checkRuntimes(ctx context.Context, env Environment) []Check {
	var checks []Check
	installed := 0
	for _, probe := range probes() {
		check, found := probe.check(ctx, env)
		if found {
			installed++
		}
		checks = append(checks, check)
	}
	if installed == 0 {
		checks = append(checks, Check{
			ID: "runtimes", Status: Fail, Summary: "runtimes: none of Codex, Claude Code or OpenCode is installed; a worker needs one",
			Fix: "install one, for example: npm install -g @openai/codex",
		})
	}

	return checks
}

func (p runtimeProbe) check(ctx context.Context, env Environment) (Check, bool) {
	binary := p.defaultBinary
	if configured := env.Getenv(p.envVar); configured != "" {
		binary = configured
	}
	path, err := env.LookPath(binary)
	if err != nil {
		return Check{ID: p.id, Status: Note, Summary: p.name + ": not found (optional; set " + p.envVar + " if it lives elsewhere)", Fix: "install: " + p.install}, false
	}

	version := "version unreadable"
	if output, err := env.Run(ctx, nil, path, "--version"); err == nil {
		version = firstLine(output)
	}
	ok, detail := p.signedIn(ctx, env, path)
	check := Check{ID: p.id, Status: OK, Summary: fmt.Sprintf("%s: %s (%s), %s", p.name, path, version, detail)}
	if !ok {
		check.Status, check.Fix = Fail, p.login
	}

	return check, true
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")

	return line
}
