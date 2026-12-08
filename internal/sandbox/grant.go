package sandbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A command grant lets one writing worker run a class of commands without
// asking, after the user allowed it once (Allow for this worker) or
// confirmed the repository's trusted commands. A grant never adds rights:
// a command it covers runs in the same runtime sandbox as one the user
// allows once, or, for Codex, in the Codex sandbox instead of outside it.
//
// The pattern language is deliberately narrow. A pattern is a list of
// literal words, optionally followed by "*", which stands for any further
// arguments. It is matched against the parsed words of a single simple
// command, never against the raw command line, and only in the directory it
// was granted for. A command that is not one simple command without shell
// operators, redirections, expansions or variable assignments has no words
// to match, so it keeps asking.

// Invocation is a worker's command that a grant could cover: a single
// simple command inside the worktree whose program and paths Grantable
// checked.
type Invocation struct {
	words []string
	cwd   string
	root  bool
}

// Pattern is a command class a grant covers.
type Pattern struct {
	words []string
	rest  bool
	// cwd is the resolved directory a per-worker grant was made in; empty
	// for a repository pattern, which applies at the worktree root.
	cwd string
}

// Reasons a command cannot be granted that the runtimes share.
const (
	ReasonUnknownSandbox = "the worker's sandbox is unknown"
	ReasonBackground     = "the command runs in the background"
)

// maxGrantableCommand bounds the commands Grantable parses.
const maxGrantableCommand = 4096

// maxLiteralWords is how many words a derived pattern keeps.
const maxLiteralWords = 3

// deniedPrograms can never be granted: shells and programs that start other
// programs, programs whose purpose is the network or another machine, git
// (whose remaining commands touch remotes or shared Git data) and tools
// that act outside the worktree.
var deniedPrograms = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true, "csh": true, "tcsh": true,
	"env": true, "exec": true, "eval": true, "command": true, "builtin": true, "xargs": true, "nohup": true,
	"time": true, "nice": true, "timeout": true, "gtimeout": true, "caffeinate": true, "script": true,
	"expect": true, "screen": true, "tmux": true, "watch": true, "parallel": true, "sudo": true, "su": true,
	"doas": true, "launchctl": true, "open": true, "osascript": true, "at": true, "batch": true,
	"crontab": true, "source": true, ".": true,
	"ssh": true, "scp": true, "sftp": true, "rsync": true, "curl": true, "wget": true, "nc": true,
	"ncat": true, "netcat": true, "socat": true, "telnet": true, "ftp": true, "tftp": true,
	"git": true, "gh": true, "glab": true, "hub": true, "docker": true, "podman": true, "kubectl": true,
	"helm": true, "aws": true, "gcloud": true, "az": true, "fly": true, "flyctl": true, "heroku": true,
	"vercel": true, "netlify": true, "firebase": true, "terraform": true, "ansible": true,
	"npx": true, "bunx": true, "pnpx": true, "uvx": true, "pipx": true, "brew": true,
	"rm": true, "mv": true, "cp": true, "ln": true, "chmod": true, "chown": true, "kill": true,
	"killall": true, "pkill": true, "security": true, "defaults": true,
	// Programs that start another program named in their arguments or run
	// code given there.
	"arch": true, "xcrun": true, "taskpolicy": true, "lldb": true, "gdb": true, "sandbox-exec": true,
	"dtrace": true, "dtruss": true, "find": true, "sed": true, "awk": true, "gawk": true, "nawk": true,
	"mawk": true, "openssl": true, "zip": true, "unzip": true, "tar": true, "vi": true, "vim": true,
	"nvim": true, "emacs": true, "ed": true, "ex": true, "less": true, "more": true, "man": true,
	// Shortcuts and Automator run the user's workflows outside the sandbox.
	"shortcuts": true, "automator": true,
	// simctl spawn runs any program in a simulator, like sh -c.
	"simctl": true,
}

// directoryBuiltins change the directory of the commands after them.
var directoryBuiltins = map[string]bool{"cd": true, "pushd": true, "popd": true}

// programName normalizes a program word for the lists above: its base
// name in lower case without a trailing version ("perl5.34" is "perl").
func programName(word string) string {
	name := strings.ToLower(filepath.Base(word))
	if trimmed := strings.TrimRight(name, "0123456789."); trimmed != "" {
		return trimmed
	}
	return name
}

// interpreters run code given on the command line; a pattern must name the
// script or subcommand they run.
var interpreters = map[string]bool{
	"python": true, "python2": true, "python3": true, "node": true, "ruby": true, "perl": true,
	"php": true, "deno": true, "bun": true, "swift": true, "lua": true, "java": true, "rscript": true,
	"tclsh": true, "pwsh": true,
}

// remoteSteps are words that name a remote, publishing or installing step.
// A command containing one as a word, or a script named after one, keeps
// asking.
var remoteSteps = map[string]bool{
	"push": true, "publish": true, "deploy": true, "upload": true, "release": true, "login": true,
	"logout": true, "fetch": true, "pull": true, "clone": true, "install": true, "uninstall": true,
	"update": true, "upgrade": true, "download": true, "sync": true, "submit": true, "send": true,
	"get": true, "add": true, "resolve": true, "remote": true, "serve": true, "tunnel": true,
	"ls-remote": true,
}

// packageAliases name installing or package-running subcommands of package
// managers (npm i, npm ci, npm exec, pnpm dlx, bun x). They count only as
// the subcommand, so a file named x.sh still passes.
var packageAliases = map[string]bool{"i": true, "ci": true, "exec": true, "dlx": true, "x": true}

// codeRunners lists, per program, the subcommands and options that run code
// given on the command line or in a file other than the project's own, so
// a pattern for the program's ordinary subcommands never covers them.
var codeRunners = map[string]struct {
	subcommands []string
	// options match with any number of leading dashes, alone or with "=";
	// a long option also as a unique prefix ("--fil=" for "--file"), and a
	// single letter anywhere in a bundle of short options ("-kfx").
	options []string
	// variables are command-line assignments that change what runs.
	variables []string
	// inValues are texts that run a program from inside another option's
	// value ("-ldflags=-extld=./x").
	inValues []string
}{
	"make": {options: []string{"eval", "E", "f", "file", "makefile"},
		variables: []string{"MAKEFILES", "MAKEFLAGS", "MFLAGS", "SHELL", ".SHELLFLAGS", "GNUMAKEFLAGS"}},
	"go": {subcommands: []string{"generate", "run", "tool"}, options: []string{"exec", "toolexec", "vettool"},
		inValues: []string{"extld", "extar"}},
	"swift": {subcommands: []string{"plugin"}, options: []string{
		"disable-sandbox", "allow-writing-to-package-directory", "allow-writing-to-directory", "allow-network-connections",
	}},
	"npm": {subcommands: []string{"exec"}}, "pnpm": {subcommands: []string{"exec", "dlx"}},
	"yarn": {subcommands: []string{"exec", "dlx"}}, "bun": {subcommands: []string{"x"}},
}

// assignedVariable returns the variable a make assignment names: the text
// before "=" without its operator (":=", "::=", ":::=", "+=", "?=", "!="),
// surrounding spaces and the modifiers override, export, private and
// unexport.
func assignedVariable(text string) string {
	fields := strings.Fields(strings.TrimRight(text, " \t:+?!"))
	for len(fields) > 1 && slices.Contains([]string{"override", "export", "private", "unexport"}, fields[0]) {
		fields = fields[1:]
	}
	if len(fields) != 1 {
		return strings.TrimSpace(text)
	}
	return fields[0]
}

// runsGivenCode reports a subcommand, option or assignment of words that
// runs code given on the command line. The table is best effort: it covers
// the tools above, not every tool's options.
func runsGivenCode(words []string) (string, bool) {
	runner, known := codeRunners[programName(words[0])]
	if !known {
		return "", false
	}
	for _, word := range words[1:] {
		if slices.Contains(runner.subcommands, word) {
			return word, true
		}
		for _, text := range runner.inValues {
			if strings.Contains(word, text) {
				return word, true
			}
		}
		if name, _, assigned := strings.Cut(word, "="); assigned && slices.Contains(runner.variables, assignedVariable(name)) {
			return word, true
		}
		if !strings.HasPrefix(word, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(word, "-"), "=")
		for _, option := range runner.options {
			switch {
			case name == option:
				return word, true
			case len(option) == 1 && !strings.HasPrefix(word, "--") && strings.Contains(name, option):
				// getopt reads "-kfx" as -k -f x.
				return word, true
			case len(option) > 1 && strings.HasPrefix(word, "--") && name != "" && strings.HasPrefix(option, name):
				// getopt_long accepts a unique prefix of a long option.
				return word, true
			}
		}
	}
	return "", false
}

// Grantable reports whether a grant could cover command, run in cwd by a
// writing worker, and returns its parsed words. It refuses everything that
// can leave the worktree by its form or its program: shell operators,
// redirections, expansions, variable assignments, launchers, network and
// remote programs, git, program paths outside the worktree, programs found
// in a directory the worker can write, and path arguments outside the
// worktree. It is checked again for every later command, so a grant never
// covers a command in a form it would refuse.
func Grantable(command, cwd string, scope Scope) (Invocation, error) {
	if len(command) > maxGrantableCommand {
		return Invocation{}, errors.New("the command is too long")
	}
	segments, ok := parseShell(unwrapShell(command))
	if !ok || len(segments) != 1 || segments[0].next != "" || segments[0].redirected {
		return Invocation{}, errors.New("only a single command without shell operators, redirections or expansions can be allowed")
	}
	start, err := grantDirectory(cwd, scope)
	if err != nil {
		return Invocation{}, err
	}
	return grantableWords(segments[0].words, start, scope)
}

// grantDirectory checks the scope and returns cwd with symbolic links
// resolved, if it lies inside the worktree.
func grantDirectory(cwd string, scope Scope) (string, error) {
	if scope.Checkout == "" || scope.LookPath == nil {
		return "", errors.New(ReasonUnknownSandbox)
	}
	for _, entry := range scope.PathEntries {
		if !filepath.IsAbs(entry) {
			return "", errors.New("the worker's PATH has a relative entry")
		}
	}
	start, err := filepath.EvalSymlinks(cwd)
	if err != nil || !within(scope.Checkout, start) {
		return "", errors.New("the command runs outside the worktree")
	}
	return start, nil
}

// grantableWords checks one simple command run in dir, a resolved
// directory inside the worktree.
func grantableWords(words []string, dir string, scope Scope) (Invocation, error) {
	if err := checkWords(words); err != nil {
		return Invocation{}, err
	}
	c := classifier{scope: scope, dirs: []string{dir}}
	program := words[0]
	if strings.Contains(program, "/") {
		if _, inside := c.resolve(dir, program); !inside {
			return Invocation{}, errors.New("the program is outside the worktree")
		}
	} else if _, trusted := c.trustedProgram(program); !trusted || builtins[program] {
		return Invocation{}, fmt.Errorf("%s is not a program found outside the worker's writable folders", program)
	}
	if c.paths(words[1:]) != Read {
		return Invocation{}, errors.New("an argument names a path outside the worktree")
	}

	invocation := Invocation{words: words, cwd: dir, root: dir == scope.Checkout}
	if err := invocation.Pattern().check(); err != nil {
		return Invocation{}, err
	}
	return invocation, nil
}

// GrantableRuntimeShell is Grantable for the shell commands of OpenCode and
// Claude Code writing workers, which often join a test run with reads
// ("cd module && mvn test 2>&1 | tail -40"). Every part but one must be a
// read inside the worktree that runs without asking anyway (Classify); the
// remaining part must pass Grantable on its own, in the directory a cd
// before it sets. The returned invocation is that part, so a grant for it
// covers the command whether it comes alone or joined with reads, and a
// grant derived from the command covers only that part. Redirections to
// /dev/null and between stdout and stderr are allowed; expansions,
// substitutions, subshells, background jobs and redirections to files are
// not.
func GrantableRuntimeShell(command, cwd string, scope Scope) (Invocation, error) {
	if len(command) > maxGrantableCommand {
		return Invocation{}, errors.New("the command is too long")
	}
	segments, ok := parseShell(unwrapShell(command))
	if !ok {
		return Invocation{}, errors.New("the command uses shell expansions, substitutions, subshells, background jobs, " +
			"here documents or redirections to files, so what it runs is only known when it runs")
	}
	start, err := grantDirectory(cwd, scope)
	if err != nil {
		return Invocation{}, err
	}
	part, err := grantedPart(segments, start, scope)
	if err != nil {
		return Invocation{}, err
	}
	dir, err := partDirectory(segments, part, start, scope)
	if err != nil {
		return Invocation{}, err
	}
	return grantableWords(segments[part].words, dir, scope)
}

// grantedPart returns the index of the one part of segments that is not a
// read inside the worktree when run from start.
func grantedPart(segments []segment, start string, scope Scope) (int, error) {
	c := classifier{scope: scope, dirs: []string{start}}
	var parts []int
	for index, segment := range segments {
		piped := segment.next == "|" || (index > 0 && segments[index-1].next == "|")
		if c.segment(segment.words, piped) == Read {
			continue
		}
		if directoryBuiltins[segment.words[0]] {
			return 0, changesDirectory(segment.words)
		}
		parts = append(parts, index)
	}
	switch len(parts) {
	case 0:
		return 0, errors.New("every part of the command only reads in the worktree; there is nothing to grant")
	case 1:
		return parts[0], nil
	}
	return 0, fmt.Errorf("more than one part of the command needs approval (%q and %q); "+
		"a grant covers one command joined only with reads in the worktree",
		strings.Join(segments[parts[0]].words, " "), strings.Join(segments[parts[1]].words, " "))
}

func changesDirectory(words []string) error {
	return fmt.Errorf("%q changes the directory; only a cd into a directory of the worktree "+
		"can come before a granted command", strings.Join(words, " "))
}

// partDirectory returns the directory segments[part] runs in. Every cd
// before it must have run, and succeeded, whenever the part runs: it is the
// first part or follows &&, and only && joins it to the part. Otherwise a
// skipped or failed cd ("true || cd a && ...", "cd a; ...") would leave the
// part in another directory than the one its paths were checked against.
func partDirectory(segments []segment, part int, start string, scope Scope) (string, error) {
	resolver := classifier{scope: scope}
	dir := start
	for index := range part {
		words := segments[index].words
		if words[0] != "cd" {
			continue
		}
		if !alwaysRunsBefore(segments, index, part) {
			return "", errors.New("a cd before the command does not always run before it (only a cd that comes first " +
				"or after &&, joined to the command with &&, counts), so the directory it runs in is open")
		}
		if len(words) != 2 {
			return "", changesDirectory(words)
		}
		target, inside := resolver.resolve(dir, words[1])
		if !inside {
			return "", changesDirectory(words)
		}
		dir, resolver.changed = target, true
	}
	return dir, nil
}

// alwaysRunsBefore reports whether segments[first] has run and succeeded
// whenever segments[last] runs. The shell's && and || bind equally from
// the left, so this holds when first starts the line or follows && and
// every operator from first to last is &&.
func alwaysRunsBefore(segments []segment, first, last int) bool {
	if first > 0 && segments[first-1].next != "&&" {
		return false
	}
	for index := first; index < last; index++ {
		if segments[index].next != "&&" {
			return false
		}
	}
	return true
}

// checkWords refuses programs and steps a grant can never cover.
func checkWords(words []string) error {
	program := words[0]
	switch {
	case directoryBuiltins[program]:
		return fmt.Errorf("%s changes the shell's directory and is never allowed as a command of its own", program)
	case strings.Contains(program, "="):
		return errors.New("a variable assignment cannot be allowed")
	case filepath.IsAbs(program):
		return errors.New("a program given by an absolute path cannot be allowed")
	case slices.Contains(strings.Split(program, "/"), ".."):
		return errors.New("a program path with .. cannot be allowed")
	case deniedPrograms[strings.ToLower(filepath.Base(program))] || deniedPrograms[programName(program)]:
		return fmt.Errorf("%s can reach the network, other folders or other programs and is never allowed for a worker", program)
	}
	if word, found := runsGivenCode(words); found {
		return fmt.Errorf("%q runs code given on the command line and is never allowed for a worker", word)
	}
	for index, word := range words {
		// A program named as an argument ("arch -arm64 sh", "SHELL=sh")
		// would run under a pattern that does not show it.
		// A quoted argument can hold a whole command ("-exec 'sh -c'"), so
		// every whitespace-separated token counts.
		_, value, _ := strings.Cut(word, "=")
		for _, part := range append(strings.Fields(word), strings.Fields(value)...) {
			if name := programName(part); index > 0 && (deniedPrograms[name] || interpreters[name]) {
				return fmt.Errorf("%q names a program that would run under the pattern and is never allowed for a worker", word)
			}
		}
		if strings.HasPrefix(word, "-") {
			continue
		}
		step := strings.ToLower(filepath.Base(word))
		step = strings.TrimSuffix(step, filepath.Ext(step))
		if remoteSteps[step] || index == 1 && packageAliases[step] {
			return fmt.Errorf("%q names a remote, publishing or installing step and is never allowed for a worker", word)
		}
	}
	return nil
}

// Pattern generalizes the invocation as shown to the user: the program and
// up to two following words before the first option, path or assignment,
// then "*" for any further arguments.
func (i Invocation) Pattern() Pattern {
	literal := 1
	for literal < len(i.words) && literal < maxLiteralWords {
		word := i.words[literal]
		if strings.HasPrefix(word, "-") || strings.ContainsAny(word, "/=") {
			break
		}
		literal++
	}
	return Pattern{words: slices.Clone(i.words[:literal]), rest: true, cwd: i.cwd}
}

// check refuses a pattern whose literal words cover code given on the
// command line.
func (p Pattern) check() error {
	if len(p.words) == 0 {
		return errors.New("the pattern is empty")
	}
	if err := checkWords(p.words); err != nil {
		return err
	}
	subcommand := len(p.words) >= 2 && !strings.HasPrefix(p.words[1], "-")
	switch {
	case interpreters[programName(p.words[0])] && !subcommand:
		return fmt.Errorf("%s runs code given on the command line; allow its script or subcommand instead", p.words[0])
	case !subcommand && !strings.Contains(p.words[0], "/"):
		// "make *" or "npm *" would cover every subcommand, installs
		// included. Only a script of the worktree stands for one task.
		return fmt.Errorf("allow %s together with its subcommand, such as %q", p.words[0], p.words[0]+" test *")
	}
	return nil
}

// Matches reports whether the pattern covers the invocation: the same
// literal words, any further arguments only after "*", and the directory
// the grant was made in (the worktree root for a repository pattern).
func (p Pattern) Matches(i Invocation) bool {
	if len(p.words) == 0 || len(i.words) < len(p.words) || (!p.rest && len(i.words) != len(p.words)) {
		return false
	}
	if p.cwd == "" && !i.root || p.cwd != "" && p.cwd != i.cwd {
		return false
	}
	return slices.Equal(p.words, i.words[:len(p.words)])
}

// ParsePattern reads one pattern of a repository's trusted commands, such
// as "swift test *". It applies at the worktree root.
func ParsePattern(line string) (Pattern, error) {
	text := strings.TrimSpace(line)
	rest := false
	if before, found := strings.CutSuffix(text, " *"); found {
		text, rest = strings.TrimSpace(before), true
	}
	segments, ok := parseShell(text)
	if !ok || len(segments) != 1 || segments[0].next != "" || segments[0].redirected {
		return Pattern{}, errors.New("a pattern is a single command of literal words, optionally followed by *")
	}
	pattern := Pattern{words: segments[0].words, rest: rest}
	if err := pattern.check(); err != nil {
		return Pattern{}, err
	}
	return pattern, nil
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:,+@%-]+$`)

// String shows the pattern as a shell would read it.
func (p Pattern) String() string {
	shown := make([]string, 0, len(p.words)+1)
	for _, word := range p.words {
		if !plainWord.MatchString(word) {
			word = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
		shown = append(shown, word)
	}
	if p.rest {
		shown = append(shown, "*")
	}
	return strings.Join(shown, " ")
}
