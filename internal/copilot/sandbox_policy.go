package copilot

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// policyInputs are what sandboxPolicy decides from. Every path is canonical
// (sandbox.CanonicalPath), because Copilot's sandbox matches the resolved
// path of a file.
type policyInputs struct {
	role worker.Role
	// home is the worker's COPILOT_HOME, which holds the policy itself.
	home       string
	privateMCP []string
	// importedSkills is the worker's copy of the imported skills, or "".
	// Copilot opens it for reading by itself.
	importedSkills string
	checkout       string
	// files are the worker's private directories and its Git configuration.
	files privateFiles
	// gitMetadata are the Git directories outside the checkout and the
	// worktree's .git pointer file; empty for a checkout that is no linked
	// worktree.
	gitMetadata []string
	// agentSettings are the directories of a writer's worktree that hold
	// agent settings (prepareAgentSettings).
	agentSettings []string
	// readable are the worker's read directories, the toolchains and the
	// dependency caches.
	readable []string
	// stores are the secret stores and the service's state directories.
	stores []sandbox.SecretStore
	// release is the Copilot CLI release the worker runs, as --version names
	// it; its bundled skills are among systemReads.
	release string
	// systemReads are the directories Copilot opens for reading by itself.
	systemReads []string
	// environment are the variables of the worker's builds. The policy does
	// not depend on them.
	environment []string
}

// sandboxSettings is the "sandbox" part of Copilot's settings.json. Every
// switch is written out, also one that has the default we want: a default
// can change with a release.
type sandboxSettings struct {
	Enabled bool `json:"enabled"`
	// AllowBypass would let the model ask to run a command outside.
	AllowBypass bool `json:"allowBypass"`
	// AddCurrentWorkingDirectory would make every checkout writable.
	AddCurrentWorkingDirectory bool `json:"addCurrentWorkingDirectory"`
	// AllowDevToolAccess would open credentials such as ~/.npmrc for reading
	// and the user's own build caches and ~/.cargo for writing.
	AllowDevToolAccess bool `json:"allowDevToolAccess"`
	// SandboxMCPServers is off for the Git tool, which must reach the
	// shared Git metadata. Explicitly imported MCP servers also run
	// with the owner's rights. Built-in servers stay disabled, and
	// Copilot loads none from the checkout over ACP (measured).
	SandboxMCPServers bool               `json:"sandboxMcpServers"`
	SandboxLSPServers bool               `json:"sandboxLspServers"`
	SandboxExtensions bool               `json:"sandboxExtensions"`
	Auth              sandboxCredentials `json:"auth"`
	UserPolicy        userPolicy         `json:"userPolicy"`
}

// sandboxCredentials would hand GitHub's token to git and gh commands.
type sandboxCredentials struct {
	Git bool `json:"git"`
	GH  bool `json:"gh"`
}

type userPolicy struct {
	Filesystem filesystemPolicy `json:"filesystem"`
	// Network has no list of allowed hosts or URLs on purpose.
	Network struct {
		AllowOutbound     bool `json:"allowOutbound"`
		AllowLocalNetwork bool `json:"allowLocalNetwork"`
	} `json:"network"`
	Seatbelt struct {
		KeychainAccess bool `json:"keychainAccess"`
	} `json:"seatbelt"`
}

// filesystemPolicy opens paths in a sandbox that is closed otherwise, apart
// from the system's own directories. A denied path wins over every grant.
type filesystemPolicy struct {
	ReadwritePaths []string `json:"readwritePaths"`
	ReadonlyPaths  []string `json:"readonlyPaths"`
	DeniedPaths    []string `json:"deniedPaths"`
}

// sandboxPolicy decides what a worker's commands may reach: a writer writes
// in its worktree and its private directories, a read-only worker only in the
// latter; both read the checkout, its Git metadata, the dependency caches and
// the read paths. It touches no file and refuses inputs it cannot express
// safely, because Copilot drops a policy with an invalid value without a word
// to its client.
func sandboxPolicy(in policyInputs) (sandboxSettings, error) {
	var paths filesystemPolicy
	paths.ReadwritePaths = []string{in.files.temp, in.files.cache}
	paths.ReadonlyPaths = []string{in.files.gitConfig}
	if in.role == worker.Writing {
		paths.ReadwritePaths = append(paths.ReadwritePaths, in.checkout)
	} else {
		paths.ReadonlyPaths = append(paths.ReadonlyPaths, in.checkout)
	}
	paths.ReadonlyPaths = withoutDuplicates(slices.Concat(paths.ReadonlyPaths, in.gitMetadata, in.agentSettings, in.readable))

	granted := slices.Concat(paths.ReadwritePaths, paths.ReadonlyPaths)
	for _, path := range granted {
		if err := checkGrant(path, in); err != nil {
			return sandboxSettings{}, err
		}
	}
	for _, store := range in.stores {
		if err := checkPath(store.Path); err != nil {
			return sandboxSettings{}, err
		}
		// A state directory that holds the worker's own directories cannot
		// be denied, since a denial wins over every grant. It stays closed
		// because nothing grants it: neither the policy (checkGrant) nor
		// Copilot itself.
		if store.State && slices.ContainsFunc(granted, func(path string) bool { return contains(store.Path, path) }) {
			for _, open := range in.systemReads {
				if contains(strings.ToLower(open), strings.ToLower(store.Path)) {
					return sandboxSettings{}, fmt.Errorf("a Copilot CLI worker cannot run with the state directory %s: Copilot opens %s for reading by itself; move the state directory out of it", store.Path, open)
				}
			}
			continue
		}
		paths.DeniedPaths = append(paths.DeniedPaths, store.Path)
	}
	paths.DeniedPaths = withoutDuplicates(append(paths.DeniedPaths, in.privateMCP...))

	return sandboxSettings{
		Enabled: true, SandboxLSPServers: true, SandboxExtensions: true,
		UserPolicy: userPolicy{Filesystem: paths},
	}, nil
}

// checkGrant refuses a path that would open more than the worker's own: the
// policy file, a state directory or a secret store.
func checkGrant(path string, in policyInputs) error {
	if err := checkPath(path); err != nil {
		return err
	}
	if contains(path, in.home) {
		return fmt.Errorf("the Copilot CLI sandbox cannot open %s: it contains the worker's Copilot home %s with the policy itself", path, in.home)
	}
	for _, store := range in.stores {
		switch {
		case store.State && contains(path, store.Path):
			return fmt.Errorf("the Copilot CLI sandbox cannot open %s: it contains the service's state directory %s", path, store.Path)
		case !store.State && contains(store.Path, path):
			return fmt.Errorf("the Copilot CLI sandbox cannot open %s: it lies in the secret store %s", path, store.Path)
		}
	}
	return nil
}

// checkPath refuses a path Copilot would read as something else: settings.json
// expands ~, $VAR and, in denied paths, globs.
func checkPath(path string) error {
	switch {
	case path == "":
		return errors.New("the Copilot CLI sandbox policy has an empty path")
	case !sandbox.ExpressiblePath(path):
		return fmt.Errorf("the Copilot CLI sandbox policy cannot name %q: it is not absolute or contains characters the sandbox rules cannot express", path)
	case path != filepath.Clean(path) || path == "/":
		return fmt.Errorf("the Copilot CLI sandbox policy cannot name %q", path)
	}
	return nil
}

// contains reports whether path is directory or lies below it.
func contains(directory, path string) bool {
	return path == directory || strings.HasPrefix(path, directory+"/")
}

func withoutDuplicates(paths []string) []string {
	unique := []string{}
	for _, path := range paths {
		if !slices.Contains(unique, path) {
			unique = append(unique, path)
		}
	}
	return unique
}

// readable reports whether the policy lets commands read path, which must be
// canonical.
func (p filesystemPolicy) readable(path string) bool {
	in := func(directory string) bool { return contains(directory, path) }
	return !slices.ContainsFunc(p.DeniedPaths, in) &&
		(slices.ContainsFunc(p.ReadwritePaths, in) || slices.ContainsFunc(p.ReadonlyPaths, in))
}

// writable reports whether the policy lets commands write path, which must be
// canonical: a denied path wins over every grant, a read-only one over a
// writable parent (both measured).
func (p filesystemPolicy) writable(path string) bool {
	in := func(directory string) bool { return contains(directory, path) }
	return slices.ContainsFunc(p.ReadwritePaths, in) && !slices.ContainsFunc(p.ReadonlyPaths, in) && !slices.ContainsFunc(p.DeniedPaths, in)
}
