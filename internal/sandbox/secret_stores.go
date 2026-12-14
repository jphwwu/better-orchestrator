package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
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
	".ssh", ".aws", ".gnupg", ".docker", ".kube", ".netrc", ".git-credentials", keychainsStore,
}

const keychainsStore = "Library/Keychains"

// maxSecretStoreEntries bounds the entries SecretStores looks at in one
// store for links that lead out of it. A test lowers it.
var maxSecretStoreEntries = 100_000

// SecretStore is a file or directory whose contents no OpenCode or Claude
// Code worker may read.
type SecretStore struct {
	// Path is the store as Seatbelt matches it (canonicalPath).
	Path string
	// File marks a store that is a single file, which a literal rule
	// matches; a directory store is matched with everything below it.
	File bool
	// State marks one of the service's state directories, the only kind of
	// store a worker's own directories may lie in (SecretStoreRules).
	State bool
}

// Keychains says whether SecretStores lists ~/Library/Keychains.
type Keychains bool

const (
	// DenyKeychains lists the Keychains, for OpenCode.
	DenyKeychains Keychains = true
	// ReadKeychains leaves them out for Claude Code, which signs in through
	// the Keychain.
	ReadKeychains Keychains = false
)

// SecretStores returns the stores no OpenCode or Claude Code worker may
// read: the user's secret stores in the home directory and Better
// Orchestrator's state directories, which hold every worker's state and the
// writing workers' worktrees.
//
// Each path is canonical, because Seatbelt checks the path a file is opened
// by after resolving links, firmlinks and case. A link to a store, in the
// worker's checkout or in a read path, is therefore denied as well. The
// reverse needs the targets: a link inside a store, such as
// ~/.ssh/id_ed25519 that a dotfile manager points at ~/dotfiles/ssh, opens
// a file outside it. SecretStores walks each home store without following
// links and lists the target of every link it finds, and the directories it
// leads to are walked in turn. The state directories are not walked: links
// in a worktree are the worker's own business.
func SecretStores(stateDirectories []string, keychains Keychains) ([]SecretStore, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home directory for the secret stores: %w", err)
	}
	return secretStores(home, stateDirectories, keychains)
}

// secretStores is SecretStores for the home directory home.
func secretStores(home string, stateDirectories []string, keychains Keychains) ([]SecretStore, error) {
	list := &storeList{seen: map[string]bool{}}
	var paths []string
	for _, name := range homeSecretStores {
		if name == keychainsStore && keychains == ReadKeychains {
			continue
		}
		paths = append(paths, filepath.Join(home, name))
	}
	if err := list.addDirectories(paths); err != nil {
		return nil, err
	}
	if err := list.addGitHubConfig(home); err != nil {
		return nil, err
	}
	for _, state := range stateDirectories {
		if state != "" {
			if _, err := list.add(state, true); err != nil {
				return nil, err
			}
		}
	}
	return list.stores, nil
}

// GitHubConfigStores includes custom locations and linked credential files.
func GitHubConfigStores(home string) ([]SecretStore, error) {
	list := &storeList{seen: map[string]bool{}}
	err := list.addGitHubConfig(home)
	return list.stores, err
}

// GitHubConfigEnv resolves both gh configuration overrides in the service's
// working directory. gh itself runs from /.
func GitHubConfigEnv() (map[string]string, error) {
	env := make(map[string]string)
	for _, name := range []string{"GH_CONFIG_DIR", "XDG_CONFIG_HOME"} {
		if value := os.Getenv(name); value != "" {
			path, err := filepath.Abs(value)
			if err != nil {
				return nil, fmt.Errorf("resolve %s: %w", name, err)
			}
			env[name] = path
		}
	}
	return env, nil
}

func (list *storeList) addGitHubConfig(home string) error {
	env, err := GitHubConfigEnv()
	if err != nil {
		return err
	}
	paths := []string{filepath.Join(home, ".config", "gh"), filepath.Join(home, "Library", "Application Support", "gh")}
	if xdg := env["XDG_CONFIG_HOME"]; xdg != "" {
		paths = append(paths, filepath.Join(xdg, "gh"))
	}
	if config := env["GH_CONFIG_DIR"]; config != "" {
		paths = append(paths, config)
	}
	return list.addDirectories(paths)
}

func (list *storeList) addDirectories(paths []string) error {
	var directories []string
	for _, path := range paths {
		store, err := list.add(path, false)
		if err != nil {
			return err
		}
		if store != nil && !store.File {
			directories = append(directories, store.Path)
		}
	}
	for len(directories) != 0 {
		linked, err := list.linkTargets(directories[0])
		if err != nil {
			return err
		}
		directories = append(directories[1:], linked...)
	}

	return nil
}

type storeList struct {
	stores []SecretStore
	seen   map[string]bool
}

// add lists path in its canonical form, unless it is listed already, and
// returns the new store or nil.
func (l *storeList) add(path string, state bool) (*SecretStore, error) {
	canonical, err := canonicalPath(path)
	if err != nil {
		return nil, fmt.Errorf("resolve the secret store %s: %w", path, err)
	}
	if !ExpressiblePath(canonical) {
		return nil, fmt.Errorf("the secret store %s contains characters the sandbox rules cannot express", canonical)
	}
	if l.seen[canonical] {
		return nil, nil
	}
	l.seen[canonical] = true

	info, err := os.Stat(canonical)
	l.stores = append(l.stores, SecretStore{Path: canonical, File: err == nil && !info.IsDir(), State: state})
	return &l.stores[len(l.stores)-1], nil
}

// linkTargets lists the target of every link in directory that leads out
// of it and returns the targets that are directories.
func (l *storeList) linkTargets(directory string) ([]string, error) {
	var linked []string
	entries := 0
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			// An unreadable entry cannot be followed by a worker either.
			return nil
		}
		if entries++; entries > maxSecretStoreEntries {
			return fmt.Errorf("the secret store %s has more than %d entries to check for links that lead out of it", directory, maxSecretStoreEntries)
		}
		if entry.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := canonicalPath(path)
		if err != nil || target == directory || strings.HasPrefix(target, directory+"/") {
			return nil
		}
		store, err := l.add(target, false)
		if err != nil {
			return err
		}
		if store != nil && !store.File {
			linked = append(linked, store.Path)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return linked, nil
	}
	return linked, err
}

// SecretStoreRules returns SBPL rules that deny reading the stores.
//
// A worker's own directories lie in a state directory: its worktree, a
// reviewer's checkout, its diff snapshot. Each readable directory in a state
// store is allowed again after the state denials. The denials of the other
// stores, home stores and link targets alike, come last and win over every
// readable directory, so a worktree or read path that a link in ~/.ssh
// points into stays unreadable where the link leads; the store wins.
// Seatbelt applies the last matching rule, so the rules belong after every
// rule that allows reading.
func SecretStoreRules(stores []SecretStore, readable []string) (string, error) {
	var rules strings.Builder
	for _, store := range stores {
		if store.State {
			rules.WriteString(denyRead(store))
		}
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
			if store.State && strings.HasPrefix(canonical, store.Path+"/") {
				rules.WriteString("(allow file-read-data (subpath " + strconv.Quote(canonical) + "))\n")
				break
			}
		}
	}

	for _, store := range stores {
		if !store.State {
			rules.WriteString(denyRead(store))
		}
	}
	return rules.String(), nil
}

func denyRead(store SecretStore) string {
	filter := "subpath"
	if store.File {
		filter = "literal"
	}
	return "(deny file-read-data (" + filter + " " + strconv.Quote(store.Path) + "))\n"
}

// WorkerReads describes what an OpenCode or Claude Code worker reads, for
// WorkerSecretRules.
type WorkerReads struct {
	// StateDirectories are the service's state directories.
	StateDirectories []string
	// Readable are the worker's own directories: its checkout, runtime
	// directory, Git directories and read directories.
	Readable []string
	// Keychains is DenyKeychains or ReadKeychains.
	Keychains Keychains
	// ReadOnly marks a read-only worker, whose profile also denies the
	// build credentials (buildCredentials).
	ReadOnly bool
	// DeniedFiles are further files the worker may not read, such as a
	// writer's env file, which only the service's own commands use.
	DeniedFiles []string
}

// buildCredentials are the files next to the dependency caches that hold
// repository passwords and tokens. A read-only worker never needs them; a
// writer keeps them, because a Maven or Gradle run the user allows in the
// runtime's sandbox reads them (the host sandbox never does).
var buildCredentials = []string{".m2/settings.xml", ".m2/settings-security.xml", ".gradle/gradle.properties"}

// WorkerSecretRules returns the secret store rules of a worker's profile.
// For a read-only worker the build credentials are file stores too; the OS
// matches the resolved path, so a link to one, in a dependency cache or in
// the checkout, is denied as well.
func WorkerSecretRules(reads WorkerReads) (string, error) {
	stores, err := WorkerSecretStores(reads)
	if err != nil {
		return "", err
	}
	return SecretStoreRules(stores, reads.Readable)
}

// WorkerSecretStores lists every store of a worker's profile: SecretStores,
// a read-only worker's build credentials and the denied files. Readable does
// not matter to it.
func WorkerSecretStores(reads WorkerReads) ([]SecretStore, error) {
	stores, err := SecretStores(reads.StateDirectories, reads.Keychains)
	if err != nil {
		return nil, err
	}
	if reads.ReadOnly {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("find the home directory for the secret stores: %w", err)
		}
		list := &storeList{stores: stores, seen: map[string]bool{}}
		for _, store := range stores {
			list.seen[store.Path] = true
		}
		for _, name := range buildCredentials {
			store, err := list.add(filepath.Join(home, name), false)
			if err != nil {
				return nil, err
			}
			if store != nil {
				store.File = true
			}
		}
		stores = list.stores
	}
	for _, file := range reads.DeniedFiles {
		if file == "" {
			continue
		}
		canonical, err := canonicalPath(file)
		if err != nil {
			return nil, fmt.Errorf("resolve the denied file %s: %w", file, err)
		}
		if !ExpressiblePath(canonical) {
			return nil, fmt.Errorf("the denied file %s contains characters the sandbox rules cannot express", canonical)
		}
		stores = append(stores, SecretStore{Path: canonical, File: true})
	}
	return stores, nil
}

// CanonicalPath is canonicalPath for a runtime that names paths in a sandbox
// of its own, such as Copilot's, which ends in Seatbelt too.
func CanonicalPath(path string) (string, error) { return canonicalPath(path) }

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
		if resolved, err := kernelPath(current); err == nil {
			return filepath.Join(append([]string{resolved}, missing...)...), nil
		} else if current == "/" {
			return "", err
		}
		missing = append([]string{filepath.Base(current)}, missing...)
	}
}
