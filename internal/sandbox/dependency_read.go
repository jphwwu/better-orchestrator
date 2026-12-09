package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// dependencyCacheCommand is the one rule for the commands that look into
// the dependency caches: unzip -l, unzip -p and javap on files there
// (unzipFromDependencyCache, javapFromDependencyCache). A writer's shell
// classifies them as reads with it; a read-only worker may run nothing else
// (DependencyCacheCommand).
func (c *classifier) dependencyCacheCommand(program string, args []string) Verdict {
	switch program {
	case "unzip":
		return c.unzipFromDependencyCache(args)
	case "javap":
		return c.javapFromDependencyCache(args)
	}
	return Ask
}

// ReasonOnlyDependencyCacheCommands is why a read-only worker's command was
// refused.
const ReasonOnlyDependencyCacheCommands = "a read-only worker runs only unzip -l ARCHIVE [MEMBER...], unzip -p ARCHIVE [MEMBER...] " +
	"and javap on a class file, a jar:file: URL or a class name with -cp, all with absolute paths inside " +
	"~/.m2/repository or ~/.gradle/caches; write the paths out in full, without ~ or $HOME"

// ReadOnlyCacheCommandsInstructions tell a read-only OpenCode or Claude Code
// worker which commands its shell runs.
const ReadOnlyCacheCommandsInstructions = "\n\nYour shell runs only these commands, to look into dependency archives: " +
	"unzip -l ARCHIVE [MEMBER...], unzip -p ARCHIVE [MEMBER...], and javap on a class file, on " +
	"jar:file:ARCHIVE!/path/Name.class or on a class name with -cp ARCHIVE, where every path is an absolute path " +
	"inside ~/.m2/repository or ~/.gradle/caches written out in full (no ~ or $HOME), one command at a time " +
	"without pipes or redirections. Better Orchestrator refuses every other command."

// DependencyCacheCommand checks the shell command of a read-only OpenCode or
// Claude Code worker, run in cwd, and returns the program, resolved, and its
// arguments. A read-only worker has no shell: it may run exactly one simple
// command that the dependency cache rule of a writer's reads accepts
// (dependencyCacheCommand), without operators, pipes, redirections or
// expansions, and nothing else. The program must be found outside the
// checkout and the worker's writable directories.
func DependencyCacheCommand(command, cwd string, scope Scope) (string, []string, error) {
	refused := errors.New(ReasonOnlyDependencyCacheCommands)
	if len(command) > maxGrantableCommand || scope.Checkout == "" || scope.LookPath == nil {
		return "", nil, refused
	}
	for _, entry := range scope.PathEntries {
		if !filepath.IsAbs(entry) {
			return "", nil, refused
		}
	}
	segments, ok := parseShell(command)
	if !ok || len(segments) != 1 || segments[0].next != "" || segments[0].redirected {
		return "", nil, refused
	}
	start, err := filepath.EvalSymlinks(cwd)
	if err != nil || !within(scope.Checkout, start) {
		return "", nil, refused
	}

	words := segments[0].words
	program := words[0]
	if program != "unzip" && program != "javap" {
		return "", nil, refused
	}
	c := classifier{scope: scope, dirs: []string{start}}
	executable, trusted := c.trustedProgram(program)
	if !trusted || executable == "" || c.dependencyCacheCommand(program, words[1:]) != Read {
		return "", nil, refused
	}
	return executable, words[1:], nil
}

// RunDependencyCacheCommand runs a read-only worker's command that
// DependencyCacheCommand accepts in the read-only host sandbox: the program
// directly, without a shell, as the only program the sandbox may start;
// without network; reading what the host sandbox reads (the checkout, the
// dependency caches, system and toolchain resources, and for javap its JDK);
// writing nothing but the run's own process marker directory, which is
// removed with the run. It checks the command again before it runs.
func RunDependencyCacheCommand(ctx context.Context, command, cwd string, scope Scope) (CommandRun, error) {
	if runtime.GOOS != "darwin" {
		return CommandRun{}, errors.New("the host sandbox requires macOS")
	}
	executable, args, err := DependencyCacheCommand(command, cwd, scope)
	if err != nil {
		return CommandRun{}, err
	}
	var jdk string
	if filepath.Base(executable) == "javap" {
		if jdk, executable, err = javapOfJDK(executable); err != nil {
			return CommandRun{}, err
		}
	}

	home, err := os.UserHomeDir()
	if err == nil {
		home, err = filepath.EvalSymlinks(home)
	}
	if err != nil {
		return CommandRun{}, err
	}
	dir, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return CommandRun{}, err
	}
	paths := hostPaths{home: home, worktree: scope.Checkout, dir: dir, readOnly: true, state: scope.StateDirectories}
	if jdk != "" {
		paths.read = []string{jdk}
	}
	for _, path := range append([]string{home, executable}, paths.worktree, paths.dir) {
		if !safePath.MatchString(path) {
			return CommandRun{}, fmt.Errorf("the path %s cannot be expressed in the sandbox rules", path)
		}
	}

	host := HostCommand{
		Command: command, Worktree: scope.Checkout, argv: append([]string{executable}, args...),
		Timeout: dependencyReadTimeout, OutputLimit: dependencyReadOutputLimit, killAtLimit: true,
	}
	return runInHostProfile(ctx, host, paths, func(paths hostPaths, tag string) (string, error) {
		return readOnlyHostProfile(paths, executable, tag), nil
	})
}

// dependencyReadTimeout and dependencyReadOutputLimit bound a read-only
// worker's command. A listing, a member or a class takes seconds and fits in
// the output; unzip -p on a crafted archive could otherwise unpack without
// end, so the run ends at the output limit.
const (
	dependencyReadTimeout     = 60 * time.Second
	dependencyReadOutputLimit = HostOutputLimit
)

// javapOfJDK returns the JDK a javap program belongs to and its javap
// launcher. A javap that is a version manager's shim or the macOS stub in
// /usr/bin is not run: the read-only host sandbox starts no other program,
// so the JDK java_home selects is used instead.
func javapOfJDK(javap string) (string, string, error) {
	if jdk := filepath.Dir(filepath.Dir(javap)); isJDK(jdk) {
		return jdk, javap, nil
	}
	output, err := exec.Command("/usr/libexec/java_home").Output()
	if err != nil {
		return "", "", errors.New("no JDK found for javap")
	}
	jdk, err := filepath.EvalSymlinks(strings.TrimSpace(string(output)))
	if err != nil || !isJDK(jdk) {
		return "", "", errors.New("no JDK found for javap")
	}
	return jdk, filepath.Join(jdk, "bin", "javap"), nil
}

func isJDK(dir string) bool {
	for _, file := range []string{"release", filepath.Join("bin", "javap")} {
		if info, err := os.Stat(filepath.Join(dir, file)); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// readOnlyHostProfile is the host sandbox profile of a read-only worker's
// command: the host sandbox's reads and services, no network, no write but
// the process marker directory, and no program but executable.
func readOnlyHostProfile(paths hostPaths, executable, tag string) string {
	quote := strconv.Quote
	run := filepath.Join(paths.marker, "run")
	profile := `(version 1)
(allow default)
(deny network*)
(deny file-read-data file-read-xattr)
(allow file-read-data file-read-xattr ` + strings.Join(hostReadAllowlist(paths), " ") + `)
(deny file-read-data file-read-xattr (subpath "/usr/local/var") (subpath "/usr/local/etc"))
(deny file-write*)
(allow file-write* (subpath ` + quote(run) + `) (literal "/dev/null") (literal "/dev/tty") (literal "/dev/dtracehelper"))
(deny file-write-unlink (literal ` + quote(run) + `))
(deny process-exec)
(allow process-exec (literal ` + quote(executable) + `))
(deny mach-lookup)
(allow mach-lookup ` + filters("global-name", hostMachServices...) + `)
(deny user-preference-read)
(allow user-preference-read (preference-domain "kCFPreferencesAnyApplication"))
(deny signal)
(allow signal (target same-sandbox))
` + EscapeRules()
	return tagDenials(profile, tag)
}
