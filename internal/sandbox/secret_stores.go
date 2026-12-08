package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// homeSecretStores are the user's secret stores, relative to the home
// directory: keys, cloud, registry and cluster credentials, Git and GitHub
// logins, and the login keychains. The list names stores, not every dot
// directory, so toolchains keep reading their settings and caches (~/.m2,
// ~/.gradle, ~/.npm, ~/.sdkman).
var homeSecretStores = []string{
	".ssh", ".aws", ".gnupg", ".config/gh", ".docker", ".kube", ".netrc", ".git-credentials", keychainsStore,
}

const keychainsStore = "Library/Keychains"

// SecretStore is a file or directory whose contents no OpenCode or Claude
// Code worker may read.
type SecretStore struct {
	// Path is the store as Seatbelt matches it (canonicalPath).
	Path string
	// Keychains marks ~/Library/Keychains. Claude Code signs in through the
	// Keychain, so its profile leaves this store readable.
	Keychains bool
}

// SecretStores returns the stores no OpenCode or Claude Code worker may
// read: the user's secret stores in the home directory and Better
// Orchestrator's state directories, which hold every worker's state and the
// writing workers' worktrees. A worker's own worktree and diff snapshot lie
// in a state directory; SecretStoreRules opens them again.
//
// Each path is canonical, because Seatbelt checks the path a file is opened
// by after resolving links, firmlinks and case. A link to a store, in the
// worker's checkout or in a read path, is therefore denied as well.
func SecretStores(stateDirectories []string) ([]SecretStore, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home directory for the secret stores: %w", err)
	}

	var stores []SecretStore
	add := func(path string, keychains bool) error {
		canonical, err := canonicalPath(path)
		if err != nil {
			return fmt.Errorf("resolve the secret store %s: %w", path, err)
		}
		if !ExpressiblePath(canonical) {
			return fmt.Errorf("the secret store %s contains characters the sandbox rules cannot express", canonical)
		}
		stores = append(stores, SecretStore{Path: canonical, Keychains: keychains})
		return nil
	}
	for _, name := range homeSecretStores {
		if err := add(filepath.Join(home, name), name == keychainsStore); err != nil {
			return nil, err
		}
	}
	for _, state := range stateDirectories {
		if state == "" {
			continue
		}
		if err := add(state, false); err != nil {
			return nil, err
		}
	}
	return stores, nil
}

// SecretStoreRules returns SBPL rules that deny reading the stores, and then
// allow reading each readable directory that lies in one: a worker's own
// worktree, its diff snapshot or its Git directories in a state directory.
// Seatbelt applies the last matching rule, so the rules belong after every
// rule that allows reading and before the denials that must win over the
// readable directories.
func SecretStoreRules(stores []SecretStore, readable []string) (string, error) {
	var rules strings.Builder
	for _, store := range stores {
		rules.WriteString("(deny file-read-data (subpath " + strconv.Quote(store.Path) + "))\n")
	}

	for _, directory := range readable {
		if directory == "" {
			continue
		}
		canonical, err := canonicalPath(directory)
		if err != nil {
			return "", fmt.Errorf("resolve the readable directory %s: %w", directory, err)
		}
		if !ExpressiblePath(canonical) {
			return "", fmt.Errorf("the readable directory %s contains characters the sandbox rules cannot express", canonical)
		}
		for _, store := range stores {
			if canonical != store.Path && strings.HasPrefix(canonical, store.Path+"/") {
				rules.WriteString("(allow file-read-data (subpath " + strconv.Quote(canonical) + "))\n")
				break
			}
		}
	}
	return rules.String(), nil
}

// canonicalPath returns the absolute path as Seatbelt matches it: links and
// firmlinks resolved and each name in the case the file system stores. A
// path that does not exist keeps the names below its deepest existing
// ancestor, so a store created later is still matched.
func canonicalPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q is not absolute", path)
	}
	var missing []string
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		if resolved, err := filesystemPath(current); err == nil {
			return filepath.Join(append([]string{resolved}, missing...)...), nil
		} else if current == "/" {
			return "", err
		}
		missing = append([]string{filepath.Base(current)}, missing...)
	}
}
