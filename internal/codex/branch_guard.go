package codex

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// branchViolation reports why a command that Codex wants to escalate must be
// denied outright: it creates a branch or moves the worktree to another one.
// The worker's branch is assigned by the orchestrator and the coordinating
// agent handles branches. It returns "" for every command it does not
// positively recognize, so those keep asking the user.
//
// The check is deliberately small. It reads simple commands, `&&`/`;`/`|`
// chains, `cd`, and one `sh -c` wrapper. Anything with command substitution
// or unbalanced quotes is not parsed, and commands that run outside the
// checkout are not its business.
func branchViolation(command, cwd, checkout, branch string, isBranch func(dir, name string) bool) string {
	segments, ok := splitCommand(command)
	if !ok {
		return ""
	}

	// A shell wrapper (`zsh -lc "..."`) carries the real script in one token.
	if len(segments) == 1 && len(segments[0]) >= 3 && isShell(segments[0][0]) {
		for i := 1; i < len(segments[0])-1; i++ {
			flag := segments[0][i]
			if strings.HasPrefix(flag, "-") && strings.HasSuffix(flag, "c") {
				return branchViolation(segments[0][i+1], cwd, checkout, branch, isBranch)
			}
		}
	}

	dir := cwd
	for _, tokens := range segments {
		tokens = skipPrefixes(tokens)
		if len(tokens) == 0 {
			continue
		}

		switch filepath.Base(tokens[0]) {
		case "cd", "pushd":
			target := ""
			if len(tokens) == 2 && !strings.ContainsAny(tokens[1], "~$*?[") {
				target = tokens[1]
			}
			if target == "" {
				return ""
			}
			dir = resolveIn(dir, target)
		case "git":
			if !within(checkout, dir) {
				continue
			}
			if reason := gitBranchChange(tokens[1:], dir, checkout, branch, isBranch); reason != "" {
				return fmt.Sprintf("You are on `%s`. Commit there; the coordinating agent handles branches.", branch)
			}
		}
	}

	return ""
}

func isShell(name string) bool {
	switch filepath.Base(name) {
	case "sh", "bash", "zsh":
		return true
	}
	return false
}

// skipPrefixes drops leading VAR=value assignments and `command`/`env`.
func skipPrefixes(tokens []string) []string {
	for len(tokens) > 0 {
		first := tokens[0]
		name, _, assignment := strings.Cut(first, "=")
		if (assignment && name != "" && !strings.ContainsAny(name, "/-.")) || first == "command" || first == "env" {
			tokens = tokens[1:]
			continue
		}
		break
	}
	return tokens
}

func resolveIn(dir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(dir, path)
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// gitBranchChange returns a nonempty marker when the git arguments (after the
// program name) create a branch or switch to a different one.
func gitBranchChange(args []string, dir, checkout, branch string, isBranch func(dir, name string) bool) string {
	for len(args) > 0 {
		switch arg := args[0]; {
		case arg == "-C" && len(args) > 1:
			dir = resolveIn(dir, args[1])
			if !within(checkout, dir) {
				return ""
			}
			args = args[2:]
		case arg == "-c" && len(args) > 1:
			args = args[2:]
		case strings.HasPrefix(arg, "--git-dir") || strings.HasPrefix(arg, "--work-tree"):
			return ""
		case strings.HasPrefix(arg, "-"):
			args = args[1:]
		default:
			return gitSubcommand(arg, args[1:], dir, branch, isBranch)
		}
	}
	return ""
}

func gitSubcommand(name string, args []string, dir, branch string, isBranch func(dir, name string) bool) string {
	var flags, positional []string
	afterSeparator := false
	for _, arg := range args {
		switch {
		case afterSeparator:
		case arg == "--":
			afterSeparator = true
		case strings.HasPrefix(arg, "-") && arg != "-":
			flags = append(flags, arg)
		default:
			positional = append(positional, arg)
		}
	}

	has := func(options ...string) bool {
		return slices.ContainsFunc(flags, func(flag string) bool {
			flag, _, _ = strings.Cut(flag, "=")
			return slices.Contains(options, flag)
		})
	}

	switch name {
	case "switch":
		if has("-c", "-C", "--create", "--force-create", "--orphan", "-d", "--detach") {
			return "creates or detaches a branch"
		}
		for _, target := range positional {
			if target != branch {
				return "switches branch"
			}
		}
	case "checkout":
		if has("-b", "-B", "--orphan", "-d", "--detach", "-t", "--track") {
			return "creates or detaches a branch"
		}
		// `git checkout A -- file` restores a file; only a lone name that is
		// a branch moves the worktree.
		if !afterSeparator && len(positional) == 1 && positional[0] != branch && isBranch(dir, positional[0]) {
			return "switches branch"
		}
	case "branch":
		if has("-d", "-D", "--delete", "-m", "-M", "--move", "-c", "-C", "--copy", "-u", "--set-upstream-to",
			"--unset-upstream", "--edit-description", "-l", "--list", "-a", "--all", "-r", "--remotes", "-v", "-vv",
			"--verbose", "--sort", "--format", "--abbrev", "--column", "--no-column", "--show-current", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at") {
			return ""
		}
		if len(positional) > 0 {
			return "creates a branch"
		}
	}
	return ""
}

// splitCommand tokenizes a shell command into simple commands separated by
// `&&`, `||`, `;`, `|`, `&` and newlines. It reports false for input it will
// not interpret.
func splitCommand(command string) ([][]string, bool) {
	if strings.Contains(command, "`") || strings.Contains(command, "$(") || strings.Contains(command, "<(") || strings.Contains(command, ">(") {
		return nil, false
	}

	var segments [][]string
	var tokens []string
	var current strings.Builder
	inToken := false
	var quote rune

	endToken := func() {
		if inToken {
			tokens = append(tokens, current.String())
			current.Reset()
			inToken = false
		}
	}
	endSegment := func() {
		endToken()
		if tokens = withoutRedirections(tokens); len(tokens) > 0 {
			segments = append(segments, tokens)
		}
		tokens = nil
	}

	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				current.WriteRune(r)
			}
		case quote == '"':
			switch {
			case r == '"':
				quote = 0
			case r == '\\' && i+1 < len(runes) && strings.ContainsRune(`"\$`+"`", runes[i+1]):
				i++
				current.WriteRune(runes[i])
			default:
				current.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inToken = r, true
		case r == '\\' && i+1 < len(runes):
			i++
			current.WriteRune(runes[i])
			inToken = true
		case r == ' ' || r == '\t':
			endToken()
		case r == '&' && ((i > 0 && runes[i-1] == '>') || (i+1 < len(runes) && runes[i+1] == '>')):
			current.WriteRune(r)
			inToken = true
		case r == ';' || r == '&' || r == '|' || r == '\n':
			endSegment()
		default:
			current.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, false
	}

	endSegment()
	return segments, true
}

// withoutRedirections drops redirection operators and their targets, which
// are not arguments of the command (`2>/dev/null`, `> out.txt`, `2>&1`).
func withoutRedirections(tokens []string) []string {
	var kept []string
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if !strings.ContainsAny(token, "<>") {
			kept = append(kept, token)
			continue
		}
		// A bare operator takes the next token as its target.
		if strings.Trim(token, "0123456789<>&") == "" && !strings.HasSuffix(token, "&") && !strings.ContainsAny(token, "&") && i+1 < len(tokens) {
			i++
		}
	}
	return kept
}

// localBranchExists reports whether name is a local or remote-tracking branch
// of the repository at dir.
func localBranchExists(dir, name string) bool {
	for _, ref := range []string{"refs/heads/" + name, "refs/remotes/" + name, "refs/remotes/origin/" + name} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--verify", "--quiet", ref).Run()
		cancel()
		if err == nil {
			return true
		}
	}
	return false
}
