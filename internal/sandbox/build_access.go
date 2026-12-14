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
	// Denied are credential files inside them.
	Denied []string
	// Environment makes the tools work offline with read-only caches.
	Environment []string
}

// NewBuildAccess selects the user's toolchains and caches from the service's
// environment and writes the Maven settings copy.
func NewBuildAccess(directories BuildDirectories) (BuildAccess, error) {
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
	node, npmConfiguration := nodeDirectories(paths)

	environment := slices.Concat(buildEnvironment(paths.temp, paths.cache), mavenEnvironment(paths.mavenSettings),
		// npm stops at a configuration it may not read, and the user's can
		// hold registry tokens. It also stops at one file for both, so the
		// second is one that does not exist.
		[]string{"NPM_CONFIG_USERCONFIG=" + os.DevNull, "NPM_CONFIG_GLOBALCONFIG=" + filepath.Join(paths.temp, "npmrc")})
	return BuildAccess{
		Read:   slices.Concat(goDirectories(paths), java, settings, node),
		Denied: npmConfiguration, Environment: environment,
	}, nil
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

// nodeDirectories returns the Node.js installation on PATH, such as one of
// nvm below the home directory, and npm's global configuration in it. A
// directory counts only with the headers or the npm every installation
// brings, so a node program elsewhere opens nothing.
func nodeDirectories(paths hostPaths) (read, denied []string) {
	program, err := exec.LookPath("node")
	if err != nil {
		return nil, nil
	}
	resolved, err := filepath.EvalSymlinks(program)
	if err != nil {
		return nil, nil
	}
	root := filepath.Dir(filepath.Dir(resolved))
	if filepath.Join(root, "bin", "node") != resolved || !expressibleToolchainDir(root, paths) {
		return nil, nil
	}
	if !slices.ContainsFunc([]string{"include/node/node_version.h", "lib/node_modules/npm/package.json"}, func(name string) bool {
		info, err := os.Stat(filepath.Join(root, name))
		return err == nil && info.Mode().IsRegular()
	}) {
		return nil, nil
	}
	return []string{root}, []string{filepath.Join(root, "etc", "npmrc")}
}
