// Package sandbox decides which commands of a writing worker run without an
// approval and supplies the OS sandbox rules that make that safe.
//
// The classifier grants no write or network access on its own. It recognizes
// worktree reads confined by the worker sandbox and own-branch Git writes
// confined by the Git broker. OpenCode and Claude Code decline unsupported
// staging and commits because approval cannot make Git metadata writable.
package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Verdict says whether a command needs the user's approval.
type Verdict int

const (
	// Ask leaves the decision with the user.
	Ask Verdict = iota
	// Read covers commands that only read inside the worktree.
	Read
	// Commit covers git add and git commit on the worker's own branch,
	// joined only with other add or commit operations.
	Commit
	// DenyCommit covers a Git write the runtime cannot perform itself.
	DenyCommit
	// RefuseCommit covers a command that commits when the worker runs with
	// commit: never (Scope.NoCommit). The broker never runs it.
	RefuseCommit
	// HostSandbox covers a foreground command Better Orchestrator runs
	// itself in the host sandbox without asking (RouteRuntimeShell,
	// RunCommand). Only RouteRuntimeShell returns it.
	HostSandbox
)

func (v Verdict) String() string {
	switch v {
	case DenyCommit:
		return "deny commit"
	case RefuseCommit:
		return "refuse commit"
	case Read:
		return "read"
	case Commit:
		return "commit"
	case HostSandbox:
		return "host sandbox"
	default:
		return "ask"
	}
}

// Scope is what a writing worker may touch without asking.
type Scope struct {
	GitWritePolicy
	// GitEnv is the launch environment for a shell with network access.
	// Auto-approved Git must have no configured external drivers in that shell.
	GitEnv []string
	// Checkout is the worker's worktree, with symbolic links resolved.
	Checkout string
	// Writable lists the other directories the sandbox lets the worker
	// write, such as its private runtime directory. A program found there
	// could have been planted by the worker.
	Writable []string
	// Commits enables delegation to RunGit for a verified linked worktree.
	Commits bool
	// NoCommit is the worker's option commit: never. A command that commits
	// is refused (RefuseCommit); staging stays with the broker.
	NoCommit bool
	// LookPath resolves a program name like the worker's shell does.
	LookPath func(string) (string, error)
	// PathEntries is the worker's PATH. A relative or empty entry resolves
	// programs inside the working directory, so it disables every program.
	PathEntries []string
	// DependencyCaches are the resolved dependency caches the worker may
	// read (DependencyCaches). unzip -l, unzip -p and javap on files there
	// run without asking; everything else in them still does.
	DependencyCaches []string
	// StateDirectories are the service's state directories; a read-only
	// worker's host sandbox reads no dependency cache that leads into one.
	StateDirectories []string
}

// Classify decides whether command, run in cwd by a writing worker, needs an
// approval.
func Classify(command, cwd string, scope Scope) Verdict {
	if scope.NoCommit && refusesCommit(command) {
		return RefuseCommit
	}
	segments, ok := gitShellSegments(command, scope.MessageTemp)
	if !ok {
		return Ask
	}
	return classifySegments(segments, cwd, scope)
}

// ClassifyRuntimeShell applies the approval policy for OpenCode and Claude
// Code, whose runtime shells have read-only access to the common Git directory.
func ClassifyRuntimeShell(command, cwd string, scope *Scope, foreground bool) Verdict {
	if scope != nil && scope.NoCommit && refusesCommit(command) {
		return RefuseCommit
	}
	var temp PrivateDir
	if scope != nil {
		temp = scope.MessageTemp
	}
	segments, literal := gitShellSegments(command, temp)
	if literal && foreground && scope != nil {
		if verdict := classifySegments(segments, cwd, *scope); verdict != Ask {
			return verdict
		}
	}

	for _, part := range segments {
		if invokesGitWrite(part.words) {
			return DenyCommit
		}
	}
	return Ask
}

func classifySegments(segments []segment, cwd string, scope Scope) Verdict {
	if scope.Checkout == "" || scope.LookPath == nil {
		return Ask
	}
	for _, entry := range scope.PathEntries {
		if !filepath.IsAbs(entry) {
			return Ask
		}
	}

	start, err := filepath.EvalSymlinks(cwd)
	if err != nil || !within(scope.Checkout, start) {
		return Ask
	}

	c := classifier{scope: scope, dirs: []string{start}}
	verdict := Read
	for i, segment := range segments {
		piped := segment.next == "|" || (i > 0 && segments[i-1].next == "|")
		got := c.segment(segment.words, piped)
		if got == Ask {
			return Ask
		}
		verdict = max(verdict, got)
	}

	if verdict == Commit {
		if _, ok := brokerSteps(segments, scope); !ok {
			return Ask
		}
	}

	return verdict
}

type classifier struct {
	scope Scope
	// dirs holds every directory the next command may run in. A failed cd
	// leaves the previous one current, so a cd adds to the set.
	dirs    []string
	changed bool
}

var builtins = map[string]bool{
	"cd": true, "pwd": true, "echo": true, "printf": true, "true": true, "false": true,
	"test": true, "[": true, "command": true, "type": true,
}

func (c *classifier) segment(words []string, piped bool) Verdict {
	program, args := words[0], words[1:]
	if strings.ContainsAny(program, "/=") {
		return Ask
	}
	executable, trusted := c.trustedProgram(program)
	if !trusted {
		return Ask
	}

	switch program {
	case "cd":
		if piped || len(args) != 1 || strings.HasPrefix(args[0], "-") {
			return Ask
		}
		return c.changeDirectory(args[0])
	case "git":
		return c.git(executable, args)
	case "command":
		if len(args) != 2 || args[0] != "-v" {
			return Ask
		}
		return Read
	case "printf":
		// Other formats can assign shell variables or evaluate arithmetic.
		if len(args) == 0 || !slices.Contains([]string{"%s", `%s\n`}, args[0]) {
			return Ask
		}
		return Read
	case "type", "which":
		return c.plain(args, nil)
	case "unzip", "javap":
		return c.dependencyCacheCommand(program, args)
	}

	check, known := readPrograms[program]
	if !known || !check(args) {
		return Ask
	}

	return c.paths(args)
}

func (c *classifier) trustedProgram(program string) (string, bool) {
	if builtins[program] {
		return "", true
	}

	found, err := c.scope.LookPath(program)
	if err != nil || !filepath.IsAbs(found) {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(found)
	if err != nil {
		return "", false
	}

	for _, path := range []string{found, resolved} {
		for _, root := range append([]string{c.scope.Checkout}, c.scope.Writable...) {
			if within(root, path) {
				return "", false
			}
		}
	}
	return resolved, true
}

func (c *classifier) changeDirectory(target string) Verdict {
	next := make([]string, 0, 2*len(c.dirs))
	for _, dir := range c.dirs {
		resolved, ok := c.resolve(dir, target)
		if !ok {
			return Ask
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return Ask
		}
		next = append(next, dir, resolved)
	}

	slices.Sort(next)
	c.dirs, c.changed = slices.Compact(next), true
	return Read
}

// paths checks every argument that could name a file: it must stay inside
// the worktree, also after resolving symbolic links. A flag's value after
// "=" counts as an argument; a short flag with an attached path does not
// pass.
func (c *classifier) paths(args []string) Verdict {
	return c.plain(args, func(arg string) bool {
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			return c.inside(arg)
		}
		if name, value, found := strings.Cut(arg, "="); found && strings.HasPrefix(name, "--") {
			// --files0-from and --files-from read a list of further
			// paths that this check never sees.
			return !strings.Contains(name, "files0-from") && !strings.Contains(name, "files-from") && c.inside(value)
		}
		if strings.Contains(arg, "files0-from") || strings.Contains(arg, "files-from") {
			return false
		}
		// A short option's attached value ("-Cdir", "-I..") can be a path,
		// also without a slash: a name that is a symbolic link or "..". In a
		// bundle ("-kCdir") the value starts after any of its letters, so
		// every suffix is checked.
		if arg[1] != '-' {
			for start := 2; start < len(arg); start++ {
				if !c.inside(arg[start:]) {
					return false
				}
			}
		}
		return !strings.Contains(arg, "/")
	})
}

func (c *classifier) plain(args []string, check func(string) bool) Verdict {
	for _, arg := range args {
		if check != nil && !check(arg) {
			return Ask
		}
	}
	return Read
}

func (c *classifier) inside(arg string) bool {
	if arg == "" {
		return true
	}
	for _, dir := range c.dirs {
		if _, ok := c.resolve(dir, arg); !ok {
			return false
		}
	}
	return true
}

// resolve returns the path arg names relative to dir and whether it stays
// inside the worktree, following every symbolic link that exists.
func (c *classifier) resolve(dir, arg string) (string, bool) {
	// Joining or cleaning before following a link can erase a component that
	// changes where the kernel resolves a subsequent "..".
	seenName := c.changed || filepath.IsAbs(arg)
	for _, component := range strings.Split(arg, "/") {
		switch component {
		case "", ".":
		case "..":
			if seenName {
				return "", false
			}
		default:
			seenName = true
		}
	}

	path := arg
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	path = filepath.Clean(path)
	if !within(c.scope.Checkout, path) {
		return "", false
	}

	resolved, err := resolveExisting(path)
	return resolved, err == nil && within(c.scope.Checkout, resolved)
}

// resolveExisting resolves the symbolic links of the longest existing prefix
// of path and keeps the rest as written.
func resolveExisting(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	base, err := resolveExisting(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, filepath.Base(path)), nil
}

func within(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(relative)
}

// shortBundle reports whether arg is a bundle of short options ("-rn") that
// contains one of letters.
func shortBundle(arg, letters string) bool {
	return len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.ContainsAny(arg[1:], letters)
}

func longOption(arg string, names ...string) bool {
	name, _, _ := strings.Cut(arg, "=")
	return strings.HasPrefix(arg, "--") && slices.Contains(names, name)
}

// readPrograms lists the programs that run without an approval when their
// arguments pass. Every program here only reads; the check rejects the
// options that would make it write a file, run another program or follow
// symbolic links out of the worktree.
var readPrograms = map[string]func(args []string) bool{
	"ls": func(args []string) bool {
		return !slices.ContainsFunc(args, func(arg string) bool {
			return shortBundle(arg, "L") || longOption(arg, "--dereference")
		})
	},
	"cat": anyOptions, "head": anyOptions, "wc": anyOptions, "nl": anyOptions, "stat": anyOptions,
	"basename": anyOptions, "dirname": anyOptions, "cut": anyOptions, "tr": anyOptions,
	"echo": anyOptions, "pwd": anyOptions, "true": anyOptions, "false": anyOptions,
	"test": anyOptions, "[": anyOptions, "cmp": anyOptions, "column": anyOptions,
	"tail": func(args []string) bool {
		return !slices.ContainsFunc(args, func(arg string) bool {
			return shortBundle(arg, "fF") || longOption(arg, "--follow", "--retry")
		})
	},
	"du": func(args []string) bool {
		return !slices.ContainsFunc(args, func(arg string) bool {
			return shortBundle(arg, "LH") || longOption(arg, "--dereference")
		})
	},
	"diff": func(args []string) bool {
		// GNU diff follows symbolic links while recursing, and -l runs pr.
		return !slices.ContainsFunc(args, func(arg string) bool {
			return shortBundle(arg, "rl") || longOption(arg, "--recursive", "--paginate")
		})
	},
	"grep": grepOptions, "egrep": grepOptions, "fgrep": grepOptions,
	"rg": func(args []string) bool {
		return !slices.ContainsFunc(args, func(arg string) bool {
			// --pre and --search-zip run other programs, --hostname-bin
			// runs one, -L follows links out of the worktree, and an
			// attached value could hide any of them.
			return shortBundle(arg, "zLf") && arg != "-f" ||
				longOption(arg, "--pre", "--pre-glob", "--search-zip", "--hostname-bin", "--follow")
		})
	},
	"find": func(args []string) bool {
		return !slices.ContainsFunc(args, func(arg string) bool {
			return slices.Contains([]string{
				"-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls",
				"-L", "-H", "-follow",
			}, arg)
		})
	},
	"sed": sedOptions,
	"sort": func(args []string) bool {
		sortFlags := regexp.MustCompile(`^-[bdfghMnrRsuV]+$`)
		for i := 0; i < len(args); i++ {
			switch arg := args[i]; {
			case arg == "-k" || arg == "-t":
				i++
			case strings.HasPrefix(arg, "-k") || (strings.HasPrefix(arg, "-t") && len(arg) == 3):
			case strings.HasPrefix(arg, "-") && arg != "-" && !sortFlags.MatchString(arg):
				return false
			}
		}
		return true
	},
	"uniq": func(args []string) bool {
		// A second operand is an output file.
		operands, afterSeparator := 0, false
		for _, arg := range args {
			switch {
			case !afterSeparator && arg == "--":
				afterSeparator = true
			case afterSeparator || !strings.HasPrefix(arg, "-") || arg == "-":
				operands++
			}
		}
		return operands <= 1
	},
}

func anyOptions([]string) bool { return true }

func grepOptions(args []string) bool {
	return !slices.ContainsFunc(args, func(arg string) bool {
		// BSD grep follows links with -R, -S and -O; GNU grep with -R.
		return shortBundle(arg, "RSOf") && arg != "-f" || longOption(arg, "--dereference-recursive")
	})
}

var sedScript = regexp.MustCompile(`^(([0-9]+|\$)(,([0-9]+|\$))?p|[0-9]+q)(;(([0-9]+|\$)(,([0-9]+|\$))?p|[0-9]+q))*;?$`)

// sedOptions allows sed only as a line printer: its scripts can otherwise
// write files (w), read them (r) or run commands (e).
func sedOptions(args []string) bool {
	scripts := 0
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "-n", "-E", "-r", "--quiet", "--silent":
		case "-e":
			if i+1 >= len(args) || !sedScript.MatchString(args[i+1]) {
				return false
			}
			i++
			scripts++
		default:
			if strings.HasPrefix(arg, "-") && arg != "-" {
				return false
			}
			if scripts == 0 {
				if !sedScript.MatchString(arg) {
					return false
				}
				scripts++
			}
		}
	}
	return scripts > 0
}
