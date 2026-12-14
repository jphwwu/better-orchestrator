package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/signin"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// runtimeState is what doctor found for one runtime.
type runtimeState int

const (
	missing runtimeState = iota
	signedOut
	ready
)

func checkRuntimes(ctx context.Context, env Environment) []Check {
	var checks []Check
	var installed, signedIn []signin.Runtime
	for _, probe := range signin.Runtimes() {
		check, state := checkRuntime(ctx, env, probe)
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
			ID: "runtimes", Status: Fail, Summary: "runtimes: none of Codex, Claude Code, OpenCode or Copilot CLI is installed; a worker needs one",
			Fix: "install one, for example: npm install -g @openai/codex",
		})
	case len(signedIn) == 0:
		// One signed-in runtime is enough; a signed-out one is only a note.
		logins := make([]string, len(installed))
		for i, probe := range installed {
			logins[i] = probe.Login
		}
		checks = append(checks, Check{
			ID: "runtimes", Status: Fail, Summary: "runtimes: none of the installed runtimes is signed in; a worker needs one",
			Fix: strings.Join(logins, " or "),
		})
	}

	return checks
}

func checkRuntime(ctx context.Context, env Environment, p signin.Runtime) (Check, runtimeState) {
	probeEnv := signin.Environment{Getenv: env.Getenv, LookPath: env.LookPath, Run: env.Run, CopilotSignedIn: env.CopilotWorkerSignedIn}
	path, err := p.Binary(probeEnv)
	if err != nil {
		return Check{ID: p.ID, Status: Note, Summary: p.Name + ": not found (optional; set " + p.EnvVar + " if it lives elsewhere)", Fix: "install: " + p.Install}, missing
	}

	version := "version unreadable"
	if output, err := env.Run(ctx, nil, path, "--version"); err == nil {
		version = firstLine(output)
	}
	state, detail := p.SignedIn(ctx, probeEnv, path, "")
	if state == signin.Failed {
		detail = "sign-in check failed: " + detail
	}
	check := Check{ID: p.ID, Status: OK, Summary: fmt.Sprintf("%s: %s (%s), %s", p.Name, path, version, detail)}
	if err := p.CheckRelease(ctx, probeEnv, path); err != nil {
		// A worker of this runtime does not start until the pinned release
		// is installed.
		check.Status, check.Summary = Note, fmt.Sprintf("%s: %s, %v", p.Name, path, err)
		return check, signedOut
	}
	if state != signin.SignedIn {
		check.Status = Note
		// A probe that could not run says nothing about the login, so logging
		// in is not the fix.
		if state == signin.SignedOut {
			check.Fix = p.Login
		}

		return check, signedOut
	}
	if p.ID == "copilot" {
		// doctor starts no ACP session, so it cannot see a keychain dialog.
		check.Summary += fmt.Sprintf("; a start that waits for a keychain dialog fails after the start limit of %s", worker.StartupTimeout)
	}

	return check, ready
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")

	return line
}
