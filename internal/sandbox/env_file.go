package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"golang.org/x/sys/unix"
)

// MaxEnvFileBytes is the largest env file the service reads.
const MaxEnvFileBytes = 64 << 10

// An env file gives a writer's commands that the service runs itself (the
// host sandbox runs and the check) the variables a test database needs,
// for example its URL and credentials. The service reads it at each
// command; records hold its path, never its values.

// EnvFileRules are the directories an env file must stay out of besides
// the fixed ones: the home directory itself, the dot entries directly
// under it, the secret stores and the workers' runtime directories.
type EnvFileRules struct {
	// StateDirectories are the service's state directories.
	StateDirectories []string
	// Refused are further directories, each with the rule that refuses
	// them, such as the worker's worktree and private directories.
	Refused []RefusedDirectory
}

// RefusedDirectory is a directory no env file may lie in, and why.
type RefusedDirectory struct {
	Path   string
	Reason string
}

// EnvFileError is a refused or unreadable env file. Its text names the path
// and the rule or the reason, never the file's contents.
type EnvFileError struct {
	Path string
	// Refused marks a rule; otherwise the file could not be read.
	Refused bool
	Reason  string
}

func (e *EnvFileError) Error() string {
	if e.Refused {
		return fmt.Sprintf("env file %q is refused: %s", e.Path, e.Reason)
	}
	return fmt.Sprintf("env file %q cannot be read: %s", e.Path, e.Reason)
}

func refusedEnvFile(path, format string, args ...any) error {
	return &EnvFileError{Path: path, Refused: true, Reason: fmt.Sprintf(format, args...)}
}

func unreadableEnvFile(path, format string, args ...any) error {
	return &EnvFileError{Path: path, Reason: fmt.Sprintf(format, args...)}
}

// IsEnvFileError reports whether err comes from an env file.
func IsEnvFileError(err error) bool {
	var envErr *EnvFileError
	return errors.As(err, &envErr)
}

// EnvFileContents are the variables of an env file, read for one command.
type EnvFileContents struct {
	// Variables are KEY=VALUE entries in the file's order.
	Variables []string
}

// Masker also hides short credentials as whole words.
func (c EnvFileContents) Masker() *Masker {
	return newMasker(c.Variables, redact.Environment(c.Variables))
}

// ResolveEnvFile checks an env file named at start and returns its path as
// the service stores it: absolute, links resolved, in the case the file
// system stores. The error names the rule that refuses it.
func ResolveEnvFile(path string, rules EnvFileRules) (string, error) {
	if !filepath.IsAbs(path) {
		return "", refusedEnvFile(path, "it must be an absolute path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", unreadableEnvFile(path, "it does not exist")
	}
	if err != nil {
		return "", unreadableEnvFile(path, "%v", errors.Unwrap(err))
	}
	canonical, err := canonicalPath(resolved)
	if err != nil {
		return "", unreadableEnvFile(path, "%v", err)
	}
	if _, err := checkEnvFile(path, canonical, rules); err != nil {
		return "", err
	}
	return canonical, nil
}

// LoadEnvFile reads the env file at path, a path ResolveEnvFile returned,
// for one command. It checks the rules again and opens each component of
// the path without following a link, so a file or directory replaced by a
// link since the start is refused. A changed file applies: each call reads
// it anew.
func LoadEnvFile(path string, rules EnvFileRules) (EnvFileContents, error) {
	resolved, err := filepath.EvalSymlinks(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return EnvFileContents{}, unreadableEnvFile(path, "it does not exist")
	case err != nil:
		return EnvFileContents{}, unreadableEnvFile(path, "%v", errors.Unwrap(err))
	case resolved != path:
		return EnvFileContents{}, refusedEnvFile(path, "it now leads through a symbolic link to %q", resolved)
	}
	checked, err := checkEnvFile(path, path, rules)
	if err != nil {
		return EnvFileContents{}, err
	}

	file, err := openWithoutLinks(path)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return EnvFileContents{}, refusedEnvFile(path, "a part of its path was replaced by a symbolic link")
		}
		return EnvFileContents{}, unreadableEnvFile(path, "%v", err)
	}
	defer file.Close()
	var opened unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &opened); err != nil {
		return EnvFileContents{}, unreadableEnvFile(path, "%v", err)
	}
	if opened.Dev != checked.Dev || opened.Ino != checked.Ino {
		return EnvFileContents{}, refusedEnvFile(path, "it was replaced while the service read it")
	}

	data, err := io.ReadAll(io.LimitReader(file, MaxEnvFileBytes+1))
	if err != nil {
		return EnvFileContents{}, unreadableEnvFile(path, "%v", err)
	}
	if len(data) > MaxEnvFileBytes {
		return EnvFileContents{}, refusedEnvFile(path, "it is larger than 64 KiB")
	}
	variables, err := parseEnvFile(data)
	if err != nil {
		return EnvFileContents{}, refusedEnvFile(path, "%v", err)
	}
	return EnvFileContents{Variables: variables}, nil
}

// checkEnvFile applies the path rules to canonical, the resolved form of
// named, and returns the file's identity.
func checkEnvFile(named, canonical string, rules EnvFileRules) (unix.Stat_t, error) {
	var info unix.Stat_t
	home, err := os.UserHomeDir()
	if err == nil {
		home, err = canonicalPath(home)
	}
	if err != nil {
		return info, unreadableEnvFile(named, "find the home directory: %v", err)
	}

	if canonical == home {
		return info, refusedEnvFile(named, "it is the home directory")
	}
	if relative, ok := strings.CutPrefix(canonical, home+"/"); ok {
		if first, _, _ := strings.Cut(relative, "/"); strings.HasPrefix(first, ".") {
			return info, refusedEnvFile(named, "it is below the dot entry ~/%s of the home directory, which holds credentials and configuration", first)
		}
	}
	for _, refused := range rules.Refused {
		if refused.Path == "" {
			continue
		}
		if directory, err := canonicalPath(refused.Path); err == nil && pathWithin(directory, canonical) {
			return info, refusedEnvFile(named, "%s", refused.Reason)
		}
	}
	for _, temporary := range []string{os.TempDir(), "/private/tmp"} {
		directory, err := canonicalPath(temporary)
		if err != nil {
			continue
		}
		if relative, ok := strings.CutPrefix(canonical, directory+"/"); ok {
			if first, _, _ := strings.Cut(relative, "/"); strings.HasPrefix(strings.ToLower(first), RuntimeDirectoryPrefix) {
				return info, refusedEnvFile(named, "it is in a worker's runtime or private directory, which a worker can write")
			}
		}
	}
	stores, err := SecretStores(rules.StateDirectories, DenyKeychains)
	if err != nil {
		return info, refusedEnvFile(named, "the secret stores cannot be listed to check it: %v", err)
	}
	for _, store := range stores {
		switch {
		case store.State && pathWithin(store.Path, canonical):
			return info, refusedEnvFile(named, "it is in the service's state directory %s, which holds every worker's state and the writing workers' worktrees", store.Path)
		case store.File && store.Path == canonical, !store.File && pathWithin(store.Path, canonical):
			return info, refusedEnvFile(named, "it is in or linked into the secret store %s", store.Path)
		}
	}

	if err := unix.Lstat(canonical, &info); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return info, unreadableEnvFile(named, "it does not exist")
		}
		return info, unreadableEnvFile(named, "%v", err)
	}
	if err := checkEnvFileMode(named, info); err != nil {
		return info, err
	}
	if !ExpressiblePath(canonical) {
		return info, refusedEnvFile(named, "its path contains characters the sandbox rules cannot express")
	}
	return info, nil
}

// checkEnvFileMode refuses anything but a regular file of the user that
// nobody else can write.
func checkEnvFileMode(named string, info unix.Stat_t) error {
	switch {
	case info.Mode&unix.S_IFMT != unix.S_IFREG:
		return refusedEnvFile(named, "it is not a regular file")
	case int(info.Uid) != os.Getuid():
		return refusedEnvFile(named, "it is not owned by you")
	case info.Mode&0o022 != 0:
		return refusedEnvFile(named, "it is writable by group or other")
	}
	return nil
}

// pathWithin reports whether path is directory or below it.
func pathWithin(directory, path string) bool {
	return path == directory || strings.HasPrefix(path, strings.TrimSuffix(directory, "/")+"/")
}

// openWithoutLinks opens the absolute path for reading, one component after
// the other, and fails if any of them is a symbolic link.
func openWithoutLinks(path string) (*os.File, error) {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if i < len(parts)-1 {
			flags |= unix.O_DIRECTORY
		}
		next, err := unix.Openat(fd, part, flags, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), path), nil
}

var envKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseEnvFile reads KEY=VALUE lines. Empty lines and lines that start with
// # are skipped. There is no export, no quote processing, no expansion and
// no multi-line value: the value is the rest of the line as it stands. The
// errors name line numbers and keys, never values.
func parseEnvFile(data []byte) ([]string, error) {
	var variables []string
	seen := map[string]bool{}
	for i, line := range strings.Split(string(data), "\n") {
		number := i + 1
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if bytes.IndexByte([]byte(line), 0) >= 0 {
			return nil, fmt.Errorf("line %d contains a NUL byte", number)
		}
		if strings.HasPrefix(trimmed, "export ") || strings.HasPrefix(trimmed, "export\t") {
			return nil, fmt.Errorf("line %d starts with export; write KEY=VALUE", number)
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("line %d is not KEY=VALUE (multi-line values are not supported)", number)
		}
		if !envKey.MatchString(key) {
			return nil, fmt.Errorf("line %d has no valid key: a key is letters, digits and _ and does not start with a digit", number)
		}
		if refusedEnvKey(key) {
			return nil, fmt.Errorf("line %d: the key %s is refused, because it changes how programs or the host sandbox run", number, key)
		}
		if seen[key] {
			return nil, fmt.Errorf("line %d repeats the key %s", number, key)
		}
		seen[key] = true
		variables = append(variables, key+"="+value)
	}
	return variables, nil
}

// refusedEnvKey reports a key an env file must not set: every variable the
// host sandbox sets or passes itself, and variables that load code or
// change how a shell, a linker, Git or a runtime starts.
func refusedEnvKey(key string) bool {
	if hostSandboxKeys()[key] || LocaleVariable(key) || ToolchainVariable(key) {
		return true
	}
	switch key {
	case "PATH", "HOME", "USER", "LOGNAME", "BASH_ENV", "ENV", "ZDOTDIR", "SHELL", "IFS", "MAVEN_ARGS",
		"PYTHONPATH", "PYTHONSTARTUP", "PERL5OPT", "RUBYOPT", "CLASSPATH":
		return true
	}
	for _, prefix := range []string{"DYLD_", "LD_", "GIT_"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return strings.HasSuffix(key, "_OPTIONS") || strings.HasSuffix(key, "_OPTS")
}

// hostSandboxKeys are the names hostEnvironment and mavenEnvironment set,
// taken from them, so the refused keys follow when they change.
var hostSandboxKeys = sync.OnceValue(func() map[string]bool {
	keys := map[string]bool{}
	env := hostEnvironment(hostPaths{home: "/home", temp: "/temp", cache: "/cache"})
	for _, entry := range append(env, mavenEnvironment("/settings.xml")...) {
		name, _, _ := strings.Cut(entry, "=")
		keys[name] = true
	}
	return keys
})
