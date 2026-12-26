package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
)

// BuildDirectories are a worker's own directories for its builds and tests.
type BuildDirectories struct {
	// ProjectOnly keeps the private build environment without opening shared caches or reading user settings.
	ProjectOnly bool
	Temp, Cache string
	// Settings receives the sanitized copy of the user's Maven settings. No
	// command may write it, and its path has no white space
	// (mavenEnvironment).
	Settings string
	// State are the service's state directories, which no dependency cache
	// may lead into.
	State []string
}

// BuildAccess is what a worker's builds and tests need besides its own
// directories, for a runtime that runs the commands in a sandbox of its own.
// The toolchains, the caches and the environment are the host sandbox's,
// from the same functions.
type BuildAccess struct {
	// Read are the toolchains, dependency caches and the Maven settings copy.
	// None of them is ever writable.
	Read []string
	// Environment makes the tools work offline with read-only caches.
	Environment []string
}

// NewBuildAccess selects the user's toolchains and caches from the service's
// environment and writes the Maven settings copy.
func NewBuildAccess(directories BuildDirectories) (BuildAccess, error) {
	// npm stops at a configuration it may not read, and the user's can
	// hold registry tokens. It also stops at one file for both, so the
	// second is a different path in the private temporary directory.
	npm := []string{"NPM_CONFIG_USERCONFIG=" + os.DevNull, "NPM_CONFIG_GLOBALCONFIG=" + filepath.Join(directories.Temp, "npmrc")}
	environment := buildEnvironment(directories.Temp, directories.Cache)
	if directories.ProjectOnly {
		return BuildAccess{Environment: append(environment, npm...)}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return BuildAccess{}, err
	}
	if home, err = filepath.EvalSymlinks(home); err != nil {
		return BuildAccess{}, err
	}
	if !safePath.MatchString(home) {
		return BuildAccess{}, errors.New("the home directory path cannot be expressed in the sandbox rules")
	}

	paths := hostPaths{home: home, temp: directories.Temp, cache: directories.Cache, state: directories.State, env: RuntimeEnvironment("")}
	paths.mavenSettings = writeMavenSettings(home, directories.Settings)
	java, settings := javaReadPaths(paths)

	environment = slices.Concat(environment, mavenEnvironment(paths.mavenSettings), npm)
	return BuildAccess{Read: slices.Concat(goDirectories(paths), java, settings, nodePaths(paths)), Environment: environment}, nil
}

// buildEnvironment points a build's temporary files and caches at the
// worker's private directories and keeps the tools from looking for
// configuration the sandbox closes.
func buildEnvironment(temp, cache string) []string {
	return []string{
		// Homebrew Node loads OpenSSL's default configuration from Homebrew
		// etc, which the host sandbox keeps outside its read allowlist.
		"OPENSSL_CONF=" + os.DevNull,
		"TMPDIR=" + temp,
		"GOTMPDIR=" + temp,
		"GOCACHE=" + filepath.Join(cache, "go-build"),
		// Clang and Swift keep modules in the user's cache directory
		// otherwise.
		"CLANG_MODULE_CACHE_PATH=" + filepath.Join(cache, "clang-module-cache"),
		// The developer tools' xcrun keeps a lookup cache in the user's
		// temporary directory, which the sandbox does not let it write.
		// macOS 27 honors only the upper-case name.
		"XCRUN_NOCACHE=1", "xcrun_nocache=1",
		// The user's Go configuration can hold credentials and is not
		// readable. zsh writes here-documents to TMPPREFIX, /tmp/zsh by
		// default.
		"GOENV=off",
		"TMPPREFIX=" + filepath.Join(temp, "zsh"),
	}
}

// nodePaths returns what a build needs of the Node.js installation on PATH,
// such as one of nvm below the home directory: the program, its own library,
// its headers and the global packages with npm. It never returns the
// installation's prefix, which can be a shared one such as ~/.local, with the
// credentials of other programs in it. A part that is a link out of the
// prefix stays closed.
func nodePaths(paths hostPaths) []string {
	program, err := exec.LookPath("node")
	if err != nil {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(program)
	if err != nil {
		return nil
	}
	prefix := filepath.Dir(filepath.Dir(resolved))
	if filepath.Join(prefix, "bin", "node") != resolved {
		return nil
	}

	parts := []string{resolved, filepath.Join(prefix, "include", "node"), filepath.Join(prefix, "lib", "node_modules")}
	libraries, _ := filepath.Glob(filepath.Join(prefix, "lib", "libnode.*"))
	var usable []string
	for _, part := range append(parts, libraries...) {
		target, err := filepath.EvalSymlinks(part)
		if err == nil && target != prefix && within(prefix, target) && expressibleToolchainDir(target, paths) {
			usable = append(usable, target)
		}
	}
	return usable
}

// systemConfigurations are the directories of system-wide configuration that
// Copilot's sandbox opens by itself, and credentialFileNames the files in them
// that tools keep logins in: registry tokens, Git headers and database or
// proxy passwords.
var (
	systemConfigurations = []string{"/usr/local/etc", "/opt/homebrew/etc", "/private/etc"}
	credentialFileNames  = []string{"npmrc", "gitconfig", "pip.conf", "gemrc", "wgetrc", "my.cnf", "odbc.ini", "redis.conf", "msmtprc"}
)

// ReadableCredentialFiles lists the known credential files outside the home
// directory's stores that a sandbox may open with a whole prefix, whether they
// exist or not: those of the system-wide configuration, and npm's global
// configuration of the Node.js on PATH, also when nothing else of that Node is
// opened (nodePaths). A caller denies them together with what their links
// lead to.
func ReadableCredentialFiles() []string {
	files := []string{"/Library/Application Support/pip/pip.conf"}
	for _, directory := range systemConfigurations {
		for _, name := range credentialFileNames {
			files = append(files, filepath.Join(directory, name))
		}
	}
	program, err := exec.LookPath("node")
	if err != nil || !filepath.IsAbs(program) {
		return files
	}
	programs := []string{program}
	if resolved, err := filepath.EvalSymlinks(program); err == nil {
		programs = append(programs, resolved)
	}
	for _, program := range programs {
		file := filepath.Join(filepath.Dir(filepath.Dir(program)), "etc", "npmrc")
		// No rule can open a path it cannot name either.
		if canonical, err := canonicalPath(file); err == nil && ExpressiblePath(canonical) && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	return files
}

// loginStores are where the runtimes and package managers keep logins,
// relative to the home directory. homeSecretStores leaves them out, because a
// runtime needs its own.
var loginStores = []string{
	".codex", ".claude", ".claude.json", ".copilot", ".local/share/opencode", ".npmrc", ".yarnrc.yml", ".pypirc",
	".cargo/credentials", ".cargo/credentials.toml", ".config/gcloud", ".azure", ".config/git", ".gitconfig",
}

// CredentialStores lists every place known to hold credentials, with its links
// resolved and whether it exists or not. No toolchain or cache a build reads
// may contain one or lie in one.
func CredentialStores() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	known, err := WorkerSecretStores(WorkerReads{Keychains: DenyKeychains, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	var stores, paths []string
	for _, store := range known {
		stores = append(stores, store.Path)
	}
	for _, name := range loginStores {
		paths = append(paths, filepath.Join(home, name))
	}
	for _, name := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "OPENCODE_DB"} {
		if path := os.Getenv(name); filepath.IsAbs(path) {
			paths = append(paths, path)
		}
	}
	if data := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(data) {
		paths = append(paths, filepath.Join(data, "opencode"))
	}
	for _, path := range paths {
		canonical, err := canonicalPath(path)
		if err != nil {
			return nil, err
		}
		stores = append(stores, canonical)
	}
	return stores, nil
}
