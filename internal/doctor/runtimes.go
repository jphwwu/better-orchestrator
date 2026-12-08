package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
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
				output, err := env.Run(ctx, []string{opencode.InMemoryDatabaseEnv}, binary, "auth", "list", "--format", "json")
				var providers []json.RawMessage
				if err != nil || json.Unmarshal([]byte(output), &providers) != nil || len(providers) == 0 {
					return false, "no provider connected"
				}
				return true, fmt.Sprintf("%d provider(s) connected", len(providers))
			},
		},
	}
}

// runtimeState is what doctor found for one runtime.
type runtimeState int

const (
	missing runtimeState = iota
	signedOut
	ready
)

func checkRuntimes(ctx context.Context, env Environment) []Check {
	var checks []Check
	var installed, signedIn []runtimeProbe
	for _, probe := range probes() {
		check, state := probe.check(ctx, env)
		if state != missing {
			installed = append(installed, probe)
		}
		if state == ready {
			signedIn = append(signedIn, probe)
		}
		checks = append(checks, check)
	}

	switch {
	case len(installed) == 0:
		checks = append(checks, Check{
			ID: "runtimes", Status: Fail, Summary: "runtimes: none of Codex, Claude Code or OpenCode is installed; a worker needs one",
			Fix: "install one, for example: npm install -g @openai/codex",
		})
	case len(signedIn) == 0:
		// One signed-in runtime is enough; a signed-out one is only a note.
		logins := make([]string, len(installed))
		for i, probe := range installed {
			logins[i] = probe.login
		}
		checks = append(checks, Check{
			ID: "runtimes", Status: Fail, Summary: "runtimes: none of the installed runtimes is signed in; a worker needs one",
			Fix: strings.Join(logins, " or "),
		})
	}

	return checks
}

func (p runtimeProbe) check(ctx context.Context, env Environment) (Check, runtimeState) {
	binary := p.defaultBinary
	if configured := env.Getenv(p.envVar); configured != "" {
		binary = configured
	}
	path, err := env.LookPath(binary)
	if err != nil {
		return Check{ID: p.id, Status: Note, Summary: p.name + ": not found (optional; set " + p.envVar + " if it lives elsewhere)", Fix: "install: " + p.install}, missing
	}

	version := "version unreadable"
	if output, err := env.Run(ctx, nil, path, "--version"); err == nil {
		version = firstLine(output)
	}
	ok, detail := p.signedIn(ctx, env, path)
	check := Check{ID: p.id, Status: OK, Summary: fmt.Sprintf("%s: %s (%s), %s", p.name, path, version, detail)}
	if !ok {
		check.Status, check.Fix = Note, p.login

		return check, signedOut
	}

	return check, ready
}

// checkCopilot looks at the GitHub Copilot CLI, which is no worker runtime: it
// only tells workers on Copilot how many AI credits are left. Better
// Orchestrator uses the CLI's own sign-in, so a missing CLI or sign-in only
// leaves the quota out; it is a note, never a failure.
func checkCopilot(ctx context.Context, env Environment) Check {
	binary := "copilot"
	if configured := env.Getenv(copilotquota.BinaryEnv); configured != "" {
		binary = configured
	}

	path, err := env.LookPath(binary)
	if err != nil {
		return Check{
			ID: "copilot", Status: Note, Fix: "install: https://docs.github.com/copilot/how-tos/copilot-cli",
			Summary: "GitHub Copilot CLI: not found (optional, shows the remaining AI credits of Copilot workers; set " + copilotquota.BinaryEnv + " if it lives elsewhere)",
		}
	}

	version := "version unreadable"
	if output, err := env.Run(ctx, nil, path, "--version"); err == nil {
		version = firstLine(output)
	}
	if env.CopilotSignedIn != nil {
		if err := env.CopilotSignedIn(ctx, path); err != nil {
			return Check{
				ID: "copilot", Status: Note, Fix: "copilot login",
				Summary: fmt.Sprintf("GitHub Copilot CLI: %s (%s), not signed in; the remaining AI credits of Copilot workers stay out", path, version),
			}
		}
	}

	return Check{ID: "copilot", Status: OK, Summary: fmt.Sprintf("GitHub Copilot CLI: %s (%s), signed in", path, version)}
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")

	return line
}
