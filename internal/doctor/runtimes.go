package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/signin"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func checkRuntimes(ctx context.Context, env Environment) []Check {
	var checks []Check
	var blockers, logins []string
	var usable bool
	probeEnv := signin.Environment{Getenv: env.Getenv, LookPath: env.LookPath, Run: env.Run, CopilotSignedIn: env.CopilotWorkerSignedIn}
	for _, runtime := range signin.Runtimes() {
		finding := runtime.Diagnose(ctx, probeEnv)
		check := runtimeCheck(runtime, finding)
		switch finding.State {
		case signin.SignedIn:
			usable = true
		case signin.Missing:
		default:
			blockers = append(blockers, runtime.Name+": "+runtimeDetail(finding))
			if finding.State == signin.SignedOut {
				logins = append(logins, runtime.Login)
			}
		}
		checks = append(checks, check)
	}
	if check := runtimePathCheck(env); check != nil {
		checks = append(checks, *check)
	}

	switch {
	case usable:
	case len(blockers) == 0:
		checks = append(checks, Check{
			ID: "runtimes", Status: Fail, Summary: "runtimes: none of Codex, Claude Code, OpenCode or Copilot CLI is installed; a worker needs one",
			Fix: "install one, for example: npm install -g @openai/codex",
		})
	default:
		checks = append(checks, Check{
			ID: "runtimes", Status: Fail,
			Summary: "runtimes: a worker needs one usable runtime; " + strings.Join(blockers, "; "),
			Fix:     strings.Join(logins, " or "),
		})
	}

	return checks
}

func runtimePathCheck(env Environment) *Check {
	path := env.Getenv("PATH")
	if path == "" {
		return nil
	}
	_, removed := sandbox.RemoveClaudePathEntries(path, env.Home)
	if len(removed) == 0 {
		return nil
	}
	return &Check{
		ID: "runtime-path", Status: Note,
		Summary: fmt.Sprintf("PATH includes %s under ~/.claude; workers do not get it", removed[0]),
	}
}

func runtimeDetail(finding signin.Finding) string {
	if finding.State == signin.Failed {
		return "sign-in check failed: " + finding.Detail
	}
	return finding.Detail
}

func runtimeCheck(p signin.Runtime, finding signin.Finding) Check {
	check := Check{ID: p.ID, Status: Note}
	switch finding.State {
	case signin.Missing:
		check.Summary = p.Name + ": not found (optional; set " + p.EnvVar + " if it lives elsewhere)"
		check.Fix = "install: " + p.Install
	case signin.VersionUnreadable, signin.WrongRelease:
		// It is installed, but no worker of it can start: that is no hint.
		check.Status = Fail
		detail := finding.Detail
		if finding.State == signin.WrongRelease && p.ID == "copilot" {
			check.Fix = copilot.ReleaseFix(copilot.ReleaseOf(detail))
			// The refusal ends with the fix, which the fix line shows.
			detail = strings.TrimSuffix(detail, "; "+check.Fix)
		} else {
			check.Fix = fmt.Sprintf("reinstall: %s (or set %s to the program)", p.Install, p.EnvVar)
		}
		check.Summary = fmt.Sprintf("%s: %s, %s; no %s worker can start", p.Name, finding.Path, detail, p.Name)
	default:
		version := finding.Version
		if version == "" {
			version = "version unreadable"
		}
		check.Summary = fmt.Sprintf("%s: %s (%s), %s", p.Name, finding.Path, version, runtimeDetail(finding))
		if finding.State == signin.SignedOut {
			check.Fix = p.Login
		}
		if finding.State == signin.SignedIn {
			check.Status = OK
			if p.ID == "copilot" {
				// doctor starts no ACP session, so it cannot see a keychain dialog.
				check.Summary += fmt.Sprintf("; a start that waits for a keychain dialog fails after the start limit of %s", worker.StartupTimeout)
			}
		}
	}
	return check
}
