package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// gitReads are the git subcommands that only read the repository. Their
// output may run drivers the user configured (textconv, external diff), never
// ones the worker defines: the worker cannot write Git configuration.
var gitReads = map[string]bool{
	"status": true, "diff": true, "log": true, "show": true, "rev-parse": true, "ls-files": true,
	"ls-tree": true, "blame": true, "cat-file": true, "merge-base": true, "rev-list": true,
	"describe": true, "shortlog": true, "grep": true, "branch": true,
}

// git classifies a git invocation. It must run at the root of the worktree:
// in a subdirectory, a repository the worker created there (with its own
// configuration and filters) would take over. Global options such as -C,
// -c, --git-dir and --work-tree are never allowed.
func (c *classifier) git(executable string, args []string) Verdict {
	if c.changed || len(c.dirs) != 1 || c.dirs[0] != c.scope.Checkout {
		return Ask
	}
	if len(args) > 0 && args[0] == "--no-pager" {
		args = args[1:]
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return Ask
	}

	// A nested repository could take over git status or git diff through a
	// worker-written .gitmodules (NestedRepository).
	if NestedRepository(c.scope.Checkout) != "" || (c.scope.GitEnv != nil && !c.gitDriverFree(executable)) {
		return Ask
	}

	subcommand, args := args[0], args[1:]
	switch {
	case slices.Contains([]string{"add", "commit", "mv", "rm", "merge", "reset"}, subcommand):
		if c.scope.Commits {
			return Commit // Classify validates the complete broker command below.
		}
		return Ask
	case !gitReads[subcommand]:
		return Ask
	}

	for _, arg := range args {
		// %G placeholders in --format and --pretty verify signatures with
		// gpg or ssh-keygen.
		if dangerousGitOption(arg) || strings.Contains(arg, "%G") || (subcommand == "grep" && shortBundle(arg, "O")) {
			return Ask
		}
	}
	if subcommand == "branch" && !branchListing(args) {
		return Ask
	}

	return c.paths(args)
}

// gitWrites are the Git subcommands that always write. Others, such as
// branch or config, write only with some arguments (invokesGitWrite).
var gitWrites = []string{
	"add", "commit", "mv", "rm", "merge", "rebase", "cherry-pick",
	"checkout", "switch", "restore", "reset", "revert", "am", "apply", "clean",
	"update-ref", "update-index", "read-tree", "write-tree", "commit-tree",
	"gc", "prune", "repack", "pull", "fetch", "push",
}

// GitWrites returns the Git subcommands that always write, for a runtime
// with rules of its own that keep them out of its shell.
func GitWrites() []string { return slices.Clone(gitWrites) }

// ShellGitWrite names the first Git write of a shell command, such as "`git
// push`", or returns "". It sees literal commands only: one hidden in a
// script or an alias is for the runtime's sandbox to stop.
func ShellGitWrite(command string) string {
	segments, _ := scanShell(unwrapShell(command))
	for _, part := range segments {
		if invokesGitWrite(part.words) {
			return stepName(part.words)
		}
	}
	return ""
}

// invokesGitWrite recognizes a literal Git subcommand even when a global
// option selects another checkout. It is used only to decline execution.
func invokesGitWrite(words []string) bool {
	cmd := gitCommand(words)
	if len(cmd) == 0 {
		return false
	}
	args := cmd[1:]
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		return false
	}

	var action string
	if len(args) > 0 {
		action = args[0]
	}
	if slices.Contains(gitWrites, cmd[0]) {
		return true
	}
	switch cmd[0] {
	case "stash":
		return action != "list" && action != "show"
	case "worktree":
		return action != "" && action != "list"
	case "submodule":
		return slices.Contains([]string{"add", "init", "deinit", "update", "set-branch", "set-url", "sync", "absorbgitdirs", "foreach"}, firstGitOperand(args))
	case "remote":
		return slices.Contains([]string{"add", "remove", "rm", "rename", "set-head", "set-branches", "set-url", "prune", "update"}, firstGitOperand(args))
	case "reflog":
		return slices.Contains([]string{"delete", "drop", "expire", "write"}, firstGitOperand(args))
	case "notes":
		return slices.Contains([]string{"add", "append", "copy", "edit", "merge", "prune", "remove"}, firstGitOperand(args))
	case "symbolic-ref":
		return symbolicRefWrites(args)
	case "branch", "tag":
		return refCommandWrites(cmd[0], args)
	case "config":
		return configWrites(args)
	}
	return false
}

// gitCommand returns the literal subcommand and its arguments, skipping env
// wrappers and global options with their values.
func gitCommand(words []string) []string {
	for len(words) > 0 {
		word := words[0]
		if word != "command" && word != "env" && !strings.Contains(word, "=") {
			break
		}
		words = words[1:]
	}
	if len(words) == 0 || filepath.Base(words[0]) != "git" {
		return nil
	}

	for args := words[1:]; len(args) > 0; args = args[1:] {
		switch args[0] {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix", "--exec-path":
			if len(args) < 2 {
				return nil
			}
			args = args[1:]
		default:
			if !strings.HasPrefix(args[0], "-") {
				return args
			}
		}
	}
	return nil
}

func gitSubcommand(words []string) string {
	if cmd := gitCommand(words); len(cmd) > 0 {
		return cmd[0]
	}
	return ""
}

func firstGitOperand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "--ref" {
			i++
			continue
		}
		if !strings.HasPrefix(args[i], "-") {
			return args[i]
		}
	}
	return ""
}

func symbolicRefWrites(args []string) bool {
	operands := 0
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-d", "--delete":
			return true
		case "-m":
			i++
		default:
			if !strings.HasPrefix(args[i], "-") {
				operands++
			}
		}
	}
	return operands > 1
}

// Both commands create a ref from a positional name unless a listing mode
// consumes it as a pattern or filter.
func refCommandWrites(command string, args []string) bool {
	var named, listing bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, _, attached := strings.Cut(arg, "=")
		switch name {
		case "--":
			return !listing && (named || len(args) > i+1)
		case "-l", "--list", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--show-current", "--verify":
			listing = true
		case "-v":
			listing = listing || command == "tag"
		case "--sort", "--format":
			if !attached {
				i++
			}
		case "-d", "-D", "--delete", "-m", "--message", "-F", "--file", "--edit-description", "--unset-upstream", "--set-upstream-to":
			return true
		default:
			if strings.HasPrefix(arg, "-u") {
				return true
			}
			if !strings.HasPrefix(arg, "-") {
				named = true
			}
		}
	}
	return named && !listing
}

// Git config has explicit verbs, legacy action flags, and a shorthand where
// a key alone reads and a key followed by a value writes.
func configWrites(args []string) bool {
	for i := 0; i < len(args); i++ {
		name, _, attached := strings.Cut(args[i], "=")
		switch name {
		case "list", "get", "--list", "-l", "--get", "--get-all", "--get-regexp", "--get-urlmatch", "--get-color", "--get-colorbool":
			return false
		case "set", "unset", "rename-section", "remove-section", "edit", "--unset", "--unset-all", "--replace-all", "--add", "--rename-section", "--remove-section", "--edit", "-e":
			return true
		case "-f", "--file", "--blob", "--type", "-t", "--default", "--comment", "--value":
			if !attached {
				i++
			}
		case "--":
			return len(args[i+1:]) >= 2
		default:
			if !strings.HasPrefix(args[i], "-") {
				return len(args[i:]) >= 2
			}
		}
	}
	return false
}

// refusesCommit reports whether any command of the line runs git commit,
// also behind syntax that parseShell does not accept.
func refusesCommit(command string) bool {
	segments, _ := scanShell(unwrapShell(command))
	return slices.ContainsFunc(segments, func(part segment) bool { return gitSubcommand(part.words) == "commit" })
}

// MentionsGit reports whether any token of any word of the command is git,
// as visiblyNeedsRuntime scans a command: a program (git, /usr/bin/git, a
// git-<name> helper), the program behind env or a global option, or a word
// inside a quoted script such as sh -c 'git commit'. Aliases (git -c
// alias.ci=commit ci) and plumbing (git commit-tree, git update-ref) commit
// without a literal git commit, so a worker that must not commit cannot be
// told apart from one that does by the subcommand; it needs the word alone.
// The raw command is scanned too, for syntax scanShell does not accept.
func MentionsGit(command string) bool {
	var words []string
	segments, _ := scanShell(unwrapShell(command))
	for _, part := range segments {
		words = append(words, part.words...)
	}
	words = append(words, strings.Fields(command)...)

	for _, word := range words {
		_, value, _ := strings.Cut(word, "=")
		for _, token := range append(strings.Fields(word), strings.Fields(value)...) {
			token = strings.Trim(token, "'\"`$(){};&|<>\\")
			name := strings.ToLower(filepath.Base(token))
			if name == "git" || strings.HasPrefix(name, "git-") {
				return true
			}
		}
	}
	return false
}

// dangerousGitOptions make a reading git command compare files outside the
// worktree (--no-index), write a file (--output), run a program
// (--ext-diff, --open-files-in-pager), descend into nested repositories
// whose configuration the worker could have written (--ignore-submodules,
// --submodule, --recurse-submodules), or ask gpg to look up keys
// (--show-signature).
var dangerousGitOptions = []string{
	"--no-index", "--output", "--ext-diff", "--open-files-in-pager",
	"--ignore-submodules", "--submodule", "--recurse-submodules", "--show-signature",
}

// dangerousGitOption reports whether arg names one of dangerousGitOptions.
// git accepts any unambiguous prefix of a long option, so "--open=CMD"
// means --open-files-in-pager; every prefix of a dangerous name counts.
func dangerousGitOption(arg string) bool {
	name, _, _ := strings.Cut(arg, "=")
	if !strings.HasPrefix(name, "--") || len(name) < 3 {
		return false
	}
	return slices.ContainsFunc(dangerousGitOptions, func(option string) bool {
		return strings.HasPrefix(option, name)
	})
}

// branchListing reports whether git branch only lists branches.
func branchListing(args []string) bool {
	listing := []string{
		"--list", "-l", "-a", "--all", "-r", "--remotes", "-v", "-vv", "--verbose", "--show-current",
		"--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--sort", "--format",
		"--column", "--no-column", "--abbrev", "--no-abbrev", "--color", "--no-color", "--omit-empty",
	}
	positional := false
	takesPattern := false
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			positional = true
			continue
		}
		name, _, _ := strings.Cut(arg, "=")
		if !slices.Contains(listing, name) {
			return false
		}
		takesPattern = takesPattern || slices.Contains([]string{
			"--list", "-l", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at",
		}, name)
	}
	return !positional || takesPattern
}

type brokerStepKind int

// These numbers also identify steps in the Git broker's crash journal.
const (
	stagePaths brokerStepKind = iota + 1
	stageWorktreePaths
	commitIndex
	stageTrackedAndCommit
	mergeBase
	abortMerge
	finishMerge
	commitWIP
	resetWIP
)

// A brokerStep holds validated Git argv and an optional worktree file
// supplied to commit on stdin. Git never reopens a worker-supplied message path.
type brokerStep struct {
	kind        brokerStepKind
	args        []string
	messageFile string
	next        string
	// amend replaces the tip instead of adding a commit.
	amend bool
}

func brokerSteps(segments []segment, scope Scope) ([]brokerStep, bool) {
	c := classifier{scope: scope, dirs: []string{scope.Checkout}}
	var steps []brokerStep
	for _, part := range segments {
		if part.redirected || (part.next != "&&" && part.next != ";" && part.next != "") ||
			len(part.words) < 2 || part.words[0] != "git" {
			return nil, false
		}

		var step brokerStep
		args := part.words[1:]
		switch args[0] {
		case "add":
			if !c.gitAdd(args[1:]) {
				return nil, false
			}
			step = brokerStep{kind: stagePaths, args: args}
		case "mv", "rm":
			argv, ok := c.worktreePathArgs(args)
			if !ok {
				return nil, false
			}
			step = brokerStep{kind: stageWorktreePaths, args: argv}
		case "merge":
			if scope.NoCommit || scope.MergeBase == "" || len(args) != 2 {
				return nil, false
			}
			switch {
			case args[1] == "--abort":
				step.kind = abortMerge
			case acceptsMergeBase(scope.MergeBase, args[1]):
				step.kind = mergeBase
			default:
				return nil, false
			}
		case "reset":
			// Only a standalone WIP reset can run. The broker verifies the
			// record and HEAD while it holds the lease.
			if scope.NoCommit || len(segments) != 1 || len(args) != 3 || args[1] != "--soft" {
				return nil, false
			}
			commit, ok := strings.CutSuffix(args[2], "~1")
			if !ok || (commit != "HEAD" && !objectID.MatchString(commit)) {
				return nil, false
			}
			step = brokerStep{kind: resetWIP, args: args}
		case "commit":
			if scope.MergeBase != "" && (len(args) == 1 || slices.Equal(args, []string{"commit", "--no-edit"})) {
				step = brokerStep{kind: finishMerge}
				break
			}
			commit, ok := c.gitCommit(args[1:])
			if !ok {
				return nil, false
			}
			step = commit
		default:
			return nil, false
		}

		step.next = part.next
		steps = append(steps, step)
	}

	return steps, len(steps) != 0
}

// refusedStep names the first command of a line that keeps the broker from
// running it, such as "`git commit`" or "`touch`". The broker validates the
// whole line before it runs any step, so a refused line stages nothing.
func refusedStep(segments []segment, scope Scope) string {
	for _, part := range segments {
		single := []segment{{words: part.words, redirected: part.redirected}}
		_, supported := brokerSteps(single, scope)
		if supported && (part.next == "&&" || part.next == ";" || part.next == "") {
			continue
		}
		return stepName(part.words)
	}
	return ""
}

// brokerRefusalReason is diagnostic only; it is called after validation fails.
func brokerRefusalReason(command string, segments []segment, scope Scope) string {
	if len(segments) == 0 || slices.ContainsFunc(segments, func(part segment) bool { return len(part.words) == 0 }) {
		return ""
	}
	example := "use `git add FILE` as a separate command"
	if first := segments[0].words[0]; slices.Contains([]string{"add", "mv", "rm", "commit", "merge"}, first) {
		return "the Git broker takes the whole command line: start it with git, as in `git " + first + " …`"
	}
	if segments[0].words[0] == "cd" {
		return "the Git broker cannot change directories; run it at the worktree root, without cd or git -C; " + example
	}
	hasWrite := slices.ContainsFunc(segments, func(part segment) bool { return invokesGitWrite(part.words) })
	for _, part := range segments {
		if len(part.words) >= 2 && part.words[0] == "git" && (part.words[1] == "-C" || strings.HasPrefix(part.words[1], "-C")) {
			return "the Git broker cannot change directories; run it at the worktree root, without cd or git -C; " + example
		}
		if part.redirected {
			return "the Git broker refused " + stepName(part.words) + ": it does not accept a redirection; run the Git command alone, without `2>&1` or `>`"
		}
		if part.next == "|" {
			return "the Git broker refused " + stepName(part.words) + ": it does not accept a pipe; run the Git command alone, without `| tail`"
		}
	}
	if hasUnquotedRedirection(command) {
		return "the Git broker does not accept a redirection; run the Git command alone, without `2>&1` or `>`"
	}
	for _, part := range segments {
		if len(part.words) == 0 {
			continue
		}
		if _, supported := brokerSteps([]segment{{words: part.words}}, scope); supported {
			continue
		}
		cmd := gitCommand(part.words)
		if hasWrite && !invokesGitWrite(part.words) {
			return "the Git broker refused " + stepName(part.words) + ": the segment is not a Git write; " + example
		}
		if len(cmd) == 0 {
			continue
		}
		args := cmd[1:]
		options := args
		if end := slices.Index(args, "--"); end >= 0 {
			options = args[:end]
		}
		switch cmd[0] {
		case "add", "rm", "mv":
			c := classifier{scope: scope, dirs: []string{scope.Checkout}}
			for i, arg := range args {
				if path := i >= len(options) || !strings.HasPrefix(arg, "-"); path && arg != "--" && !c.gitPath(arg) {
					return "the Git broker refused `git " + cmd[0] + "`: `" + arg + "` is no plain path inside the worktree; name files relative to its root, as in `git " + cmd[0] + " docs/page.md`"
				}
			}
			if slices.Contains(options, "-p") || slices.Contains(options, "--patch") {
				return "the Git broker refused `git add`: interactive staging is unsupported and the index cannot be unstaged; use `git add FILE` and commit in the wanted order instead"
			}
		case "restore":
			if slices.Contains(args, "--staged") || slices.Contains(args, "-S") {
				return "the Git broker refused `git restore`: `git restore --staged` is unsupported; the index cannot be unstaged; use `git add FILE` and commit in the wanted order instead"
			}
		case "reset":
			if len(args) > 0 && args[0] != "--soft" && !strings.HasPrefix(args[0], "-") {
				return "the Git broker refused `git reset`: `git reset FILE` is unsupported; the index cannot be unstaged; use `git add FILE` and commit in the wanted order instead"
			}
		case "commit":
			if reason := commitRefusalReason(args, scope); reason != "" {
				return reason
			}
		}
		return ""
	}
	return ""
}

func hasUnquotedRedirection(command string) bool {
	var quote rune
	escaped := false
	for _, r := range command {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			}
			continue
		}
		if r == '\'' || r == '"' || r == '`' {
			quote = r
		} else if r == '>' || r == '<' {
			return true
		}
	}
	return false
}

func commitRefusalReason(args []string, scope Scope) string {
	c := classifier{scope: scope, dirs: []string{scope.Checkout}}
	var options []string
	var paths bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			paths = paths || i+1 < len(args)
			break
		}
		if !strings.HasPrefix(arg, "-") {
			paths = true
			continue
		}
		options = append(options, arg)
		name, _, attached := strings.Cut(arg, "=")
		shortMessage := strings.HasPrefix(name, "-") && !strings.HasPrefix(name, "--") &&
			slices.Contains([]string{"m", "F"}, strings.TrimLeft(name[1:], "aqsnv"))
		if (shortMessage || slices.Contains([]string{"--message", "--file", "--author", "--date"}, name)) && !attached && i+1 < len(args) {
			i++
			options = append(options, args[i])
		}
	}
	if paths {
		if _, ok := c.gitCommit(options); ok {
			return "the Git broker refused `git commit`: it cannot make a path-limited commit; use `git add FILE`, then `git commit -m 'message'` without a path"
		}
	}
	if !paths {
		// If replacing the message with a literal makes this a valid commit,
		// its message form was the reason for refusal.
		var withoutMessage []string
		for i := 0; i < len(options); i++ {
			name, _, attached := strings.Cut(options[i], "=")
			shortMessage := strings.HasPrefix(name, "-") && !strings.HasPrefix(name, "--") &&
				slices.Contains([]string{"m", "F"}, strings.TrimLeft(name[1:], "aqsnv"))
			if shortMessage || slices.Contains([]string{"--message", "--file"}, name) {
				if shortMessage && len(name) > 2 {
					withoutMessage = append(withoutMessage, name[:len(name)-1])
				}
				if !attached && i+1 < len(options) {
					i++
				}
				continue
			}
			withoutMessage = append(withoutMessage, options[i])
		}
		if _, ok := c.gitCommit(append(withoutMessage, "-m", "message")); ok {
			return "the Git broker refused `git commit`: it cannot read that commit message; use `git commit -m 'message'` or `git commit -F FILE` with a readable file in the worktree or $TMPDIR"
		}
	}
	return ""
}

// stepName names a command for a message: "`git commit`" for a git
// invocation, the program otherwise.
func stepName(words []string) string {
	if subcommand := gitSubcommand(words); subcommand != "" {
		return "`git " + subcommand + "`"
	}
	if len(words) == 0 {
		return ""
	}
	return "`" + words[0] + "`"
}

func (c *classifier) gitPath(path string) bool {
	return path != "" && !strings.HasPrefix(path, ":") && c.inside(path)
}

func (c *classifier) worktreePathArgs(args []string) ([]string, bool) {
	command := args[0]
	argv := []string{command}
	paths := args[1:]
	for command == "rm" && len(paths) > 0 {
		flags, short := strings.CutPrefix(paths[0], "-")
		if paths[0] != "--cached" && !(short && flags != "" && strings.Trim(flags, "fqr") == "") {
			break
		}
		argv = append(argv, paths[0])
		paths = paths[1:]
	}

	explicit := len(paths) > 0 && paths[0] == "--"
	if explicit {
		paths = paths[1:]
	}
	if len(paths) == 0 || (command == "mv" && len(paths) < 2) {
		return nil, false
	}
	for _, path := range paths {
		if (!explicit && strings.HasPrefix(path, "-")) || !c.gitPath(path) {
			return nil, false
		}
	}
	return append(append(argv, "--"), paths...), true
}

func (c *classifier) gitAdd(args []string) bool {
	options := true
	for _, arg := range args {
		switch {
		case options && arg == "--":
			options = false
		case options && strings.HasPrefix(arg, "-"):
			if !slices.Contains([]string{"-A", "--all", "-u", "--update", "-N", "--intent-to-add", "-v", "--verbose",
				"-f", "--force", "-n", "--dry-run", "--ignore-errors"}, arg) {
				return false
			}
		case !c.gitPath(arg):
			return false
		}
	}
	return true
}

func (c *classifier) gitCommit(args []string) (brokerStep, bool) {
	argv := []string{"commit"}
	kind := commitIndex
	var messageFile string
	var message, amend, noEdit bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, value, attached := strings.Cut(arg, "=")
		switch {
		case arg == "--":
			if i != len(args)-1 {
				return brokerStep{}, false
			}
			continue
		case !strings.HasPrefix(arg, "-"):
			// A path-limited commit constructs a temporary index and publishes
			// it before a gitlink check. Stage the paths explicitly instead.
			return brokerStep{}, false
		case arg == "--all":
			kind = stageTrackedAndCommit
			continue
		case arg == "--amend":
			amend = true
		case arg == "--no-edit":
			noEdit = true
		case slices.Contains([]string{"--quiet", "--signoff", "--allow-empty", "--allow-empty-message", "--no-verify"}, arg):
		default:
			if !strings.HasPrefix(arg, "--") {
				letters := strings.TrimLeft(arg[1:], "aqsnv")
				if strings.Contains(arg, "a") {
					kind = stageTrackedAndCommit
					arg = strings.ReplaceAll(arg, "a", "")
				}
				switch letters {
				case "":
					if arg != "-" {
						argv = append(argv, arg)
					} else if args[i] == "-" {
						return brokerStep{}, false
					}
					continue
				case "m":
					name = "--message"
				case "F":
					name = "--file"
				default:
					return brokerStep{}, false
				}
				attached = false
			}
			if !slices.Contains([]string{"--message", "--file", "--author", "--date"}, name) {
				return brokerStep{}, false
			}
			if !attached {
				i++
				if i == len(args) {
					return brokerStep{}, false
				}
				value = args[i]
			}
			switch name {
			case "--message":
				message = true
			case "--file":
				path, allowed := c.messagePath(value)
				if messageFile != "" || !allowed {
					return brokerStep{}, false
				}
				messageFile, message = path, true
				if attached {
					arg = "--file=-"
				} else {
					value = "-"
				}
			}
			argv = append(argv, arg)
			if !attached {
				argv = append(argv, value)
			}
			continue
		}
		argv = append(argv, arg)
	}
	if !message && !(amend && noEdit) {
		return brokerStep{}, false
	}

	return brokerStep{kind: kind, args: argv, messageFile: messageFile, amend: amend}, true
}

const driverKeys = `^(include(if)?\.|filter\.|diff\..*\.(command|textconv)$|diff\.external$|gpg\..*program$|core\.alternaterefscommand$|commit\.gpgsign$|log\.showsignature$)`

// A configured driver can name a tracked script. Includes can also load config
// from a worker-writable file. Ask before running Git in either case.
func (c *classifier) gitDriverFree(git string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// Only configuration inputs belong in a host-side Git invocation. Runtime
	// loader settings and private temporary directories belong to the worker.
	env := []string{"PATH=/usr/bin:/bin", "TMPDIR=" + os.TempDir()}
	for _, entry := range c.scope.GitEnv {
		name, value, _ := strings.Cut(entry, "=")
		switch {
		case name == "GIT_EXTERNAL_DIFF" && value != "":
			return false
		case name == "HOME" || name == "XDG_CONFIG_HOME" || strings.HasPrefix(name, "GIT_CONFIG") || name == "GIT_DIR" || name == "GIT_WORK_TREE":
			env = append(env, entry)
		}
	}

	return checkDriverConfig(func(args []string, allowedCodes ...int) (string, error) {
		cmd := exec.CommandContext(ctx, git, append([]string{"-C", c.scope.Checkout}, args...)...)
		cmd.Env = env
		output, err := cmd.Output()
		var status *exec.ExitError
		if errors.As(err, &status) && slices.Contains(allowedCodes, status.ExitCode()) {
			return "", nil
		}
		if err == nil && len(output) == 0 {
			return "", errors.New("git config returned an empty match")
		}
		return string(output), err
	}) == nil
}

// Check both the classifier's and the Git broker's actual configuration.
// git config --get-regexp returns 1 for an empty selection.
func checkDriverConfig(query func([]string, ...int) (string, error)) error {
	output, err := query([]string{"config", "--no-includes", "--null", "--get-regexp", driverKeys}, 0, 1)
	if err != nil || output == "" {
		return err
	}

	for _, record := range strings.Split(strings.TrimSuffix(output, "\x00"), "\x00") {
		key, value, _ := strings.Cut(record, "\n")
		if (key == "commit.gpgsign" || key == "log.showsignature") && slices.Contains([]string{"false", "no", "off", "0"}, strings.ToLower(value)) {
			continue
		}
		return errors.New("the broker requires Git configuration without external drivers or includes")
	}
	return nil
}
