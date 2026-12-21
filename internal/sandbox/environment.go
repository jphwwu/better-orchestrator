package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// BaseVariable reports the user, path, locale, proxy and certificate
// settings that every runtime process may inherit. None of them is a
// credential of its own; a proxy URL with embedded credentials stays a known
// limit.
func BaseVariable(name string) bool {
	switch name {
	case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS", "CODEX_CA_CERTIFICATE":
		return true
	}
	return LocaleVariable(name)
}

// LocaleVariable reports the language, time zone and locale settings.
func LocaleVariable(name string) bool {
	switch name {
	case "LANG", "LANGUAGE", "TZ", "LC_ALL", "LC_CTYPE", "LC_MESSAGES", "LC_COLLATE",
		"LC_MONETARY", "LC_NUMERIC", "LC_TIME":
		return true
	}
	return false
}

// ToolchainVariable identifies build tool settings shared by all writing
// runtimes: installation and cache paths and module path patterns. Settings
// that can hold credentials, such as GOPROXY, registry tokens or JVM and Node
// options, stay out.
func ToolchainVariable(name string) bool {
	switch name {
	case "JAVA_HOME", "JDK_HOME", "GOPATH", "GOROOT", "GOMODCACHE", "GOFLAGS", "GOTOOLCHAIN",
		// Patterns that keep private module paths away from the public proxy
		// and checksum database.
		"GOPRIVATE", "GONOPROXY", "GONOSUMDB", "GOINSECURE",
		"DEVELOPER_DIR", "SDKROOT",
		"RUSTUP_HOME", "CARGO_HOME", "VOLTA_HOME", "ANDROID_HOME", "ANDROID_SDK_ROOT", "GRADLE_USER_HOME":
		return true
	}
	return false
}

// sshAgentVariables reach the user's SSH agent. A worker with a shell could
// authenticate as the user through the agent without reading a key, and no
// worker needs it: Git runs through the broker in the service, and writers
// have no network. The service keeps them in its own environment.
var sshAgentVariables = []string{"SSH_AUTH_SOCK", "SSH_AGENT_PID"}

// WithoutWorkerCredentials strips the SSH agent and GitHub CLI credentials and configuration. Use it on a
// worker environment that starts from the service's own; RuntimeEnvironment
// and the host sandbox select variables and never pass them.
func WithoutWorkerCredentials(env []string) []string {
	filtered := slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(sshAgentVariables, name) || strings.HasPrefix(name, "GH_") || name == "GITHUB_TOKEN" || name == "GITHUB_ENTERPRISE_TOKEN" || name == "BETTER_ORCHESTRATOR_GH"
	})
	home := lookupEnv(filtered, "HOME")
	for i, entry := range filtered {
		if path, found := strings.CutPrefix(entry, "PATH="); found {
			path, _ = RemoveClaudePathEntries(path, home)
			filtered[i] = "PATH=" + path
		}
	}
	return filtered
}

// RuntimeEnvironment selects the base and toolchain variables plus the
// runtime's configuration directory from the service's environment.
func RuntimeEnvironment(configDirectoryVariable string) []string {
	environment := []string{} // A nil Cmd.Env would inherit the entire parent environment.
	home, _ := os.UserHomeDir()
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if BaseVariable(name) || ToolchainVariable(name) || name == configDirectoryVariable {
			if name == "PATH" {
				value, _ = RemoveClaudePathEntries(value, home)
				entry = "PATH=" + value
			}
			environment = append(environment, entry)
		}
	}
	return environment
}

// RemoveClaudePathEntries removes PATH entries under ~/.claude from path and
// returns them in order. It resolves symbolic links on the home directory and
// each entry, so a link into ~/.claude is removed too.
func RemoveClaudePathEntries(path, home string) (string, []string) {
	if path == "" {
		return "", nil
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return path, nil
	}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	claude := filepath.Join(filepath.Clean(home), ".claude")
	separator := string(filepath.ListSeparator)
	var kept, removed []string
	for _, entry := range filepath.SplitList(path) {
		if inClaudePath(entry, claude) {
			removed = append(removed, entry)
			continue
		}
		kept = append(kept, entry)
	}
	return strings.Join(kept, separator), removed
}

func inClaudePath(entry, claude string) bool {
	if entry == "" {
		return false
	}
	resolved := entry
	if path, err := filepath.EvalSymlinks(entry); err == nil {
		resolved = path
	}
	resolved = filepath.Clean(resolved)
	return resolved == claude || strings.HasPrefix(resolved, claude+string(filepath.Separator))
}
