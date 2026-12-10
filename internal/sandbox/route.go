package sandbox

import (
	"path/filepath"
	"slices"
	"strings"
)

// networkPrograms are programs whose purpose is the network or another
// machine. A command naming one visibly needs the network and asks as
// before instead of failing in the host sandbox. Each of them is also in
// deniedPrograms.
var networkPrograms = map[string]bool{
	"ssh": true, "scp": true, "sftp": true, "rsync": true, "curl": true, "wget": true, "nc": true,
	"ncat": true, "netcat": true, "socat": true, "telnet": true, "ftp": true, "tftp": true,
	"gh": true, "glab": true, "hub": true, "docker": true, "podman": true, "kubectl": true,
	"helm": true, "aws": true, "gcloud": true, "az": true, "fly": true, "flyctl": true, "heroku": true,
	"vercel": true, "netlify": true, "firebase": true, "terraform": true, "ansible": true,
	"npx": true, "bunx": true, "pnpx": true, "uvx": true, "pipx": true, "brew": true,
}

// packageManagers are the programs whose installing subcommands
// packageAliases name.
var packageManagers = map[string]bool{"npm": true, "pnpm": true, "yarn": true, "bun": true}

// RouteRuntimeShell decides where a writing OpenCode or Claude Code worker's
// shell command runs (ADR 0009). It returns what ClassifyRuntimeShell
// returns for recognized reads and Git writes. Of the rest, a foreground
// command runs in the host sandbox (HostSandbox) unless it visibly needs
// the network or a simulator: a remote or installing word of the grant
// rules, a network program, simctl, or xcodebuild testing on a simulator.
// Those and background commands ask as before (Ask).
//
// The word lists only spare a run that would fail; the host sandbox is the
// boundary. A command that hides a network step still runs there without
// network, and a denial asks the user before it runs again.
func RouteRuntimeShell(command, cwd string, scope *Scope, foreground bool) Verdict {
	if verdict := ClassifyRuntimeShell(command, cwd, scope, foreground); verdict != Ask {
		return verdict
	}
	if !foreground || scope == nil || scope.Checkout == "" {
		return Ask
	}

	segments, _ := scanShell(unwrapShell(command))
	for _, segment := range segments {
		if visiblyNeedsRuntime(segment.words) {
			return Ask
		}
	}
	return HostSandbox
}

// NeedsSimulator reports a command that visibly reaches the iOS
// Simulator: simctl, or xcodebuild with a simulator destination or SDK.
func NeedsSimulator(command string) bool {
	segments, _ := scanShell(unwrapShell(command))
	for _, segment := range segments {
		xcodebuild, simulator := false, false
		for _, word := range segment.words {
			for _, token := range strings.Fields(word) {
				name := programName(token)
				if name == "simctl" {
					return true
				}
				xcodebuild = xcodebuild || name == "xcodebuild"
				simulator = simulator || strings.Contains(strings.ToLower(token), "simulator")
			}
		}
		if xcodebuild && simulator {
			return true
		}
	}
	return false
}

// visiblyNeedsRuntime reports a simple command that needs the network or a
// simulator, which the host sandbox denies. Every whitespace-separated
// token of every word counts, so a quoted script ("sh -c 'npm install'")
// is seen too. xcodebuild with a simulator destination or SDK needs
// CoreSimulator to resolve it, for a build as for a test.
func visiblyNeedsRuntime(words []string) bool {
	// These local Git verbs share their spelling with remote steps. Keep
	// scanning the wrappers and operands for programs that need the runtime.
	if cmd := gitCommand(words); len(cmd) > 0 {
		prefix := words[:len(words)-len(cmd)]
		switch {
		case cmd[0] == "remote":
			args := cmd[1:]
			if len(args) > 0 && (args[0] == "-v" || args[0] == "--verbose") {
				args = args[1:]
			}
			if len(args) == 0 || args[0] == "get-url" {
				words = slices.Concat(prefix, args)
			}
		case cmd[0] == "config" && len(cmd) > 1 && cmd[1] == "get":
			words = slices.Concat(prefix, cmd[2:])
		}
	}

	var tokens []string
	for _, word := range words {
		_, value, _ := strings.Cut(word, "=")
		tokens = append(tokens, strings.Fields(word)...)
		tokens = append(tokens, strings.Fields(value)...)
	}

	xcodebuild, simulator := false, false
	for index, token := range tokens {
		name := programName(token)
		step := strings.ToLower(filepath.Base(token))
		step = strings.TrimSuffix(step, filepath.Ext(step))
		switch {
		case networkPrograms[name] || networkPrograms[strings.ToLower(filepath.Base(token))] || name == "simctl":
			return true
		case !strings.HasPrefix(token, "-") && (remoteSteps[step] || index == 1 && packageAliases[step] && packageManagers[programName(tokens[0])]):
			return true
		case name == "xcodebuild":
			xcodebuild = true
		}
		simulator = simulator || strings.Contains(strings.ToLower(token), "simulator")
	}
	return xcodebuild && simulator
}
