package copilot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// sandboxAccess is what an open knows about the worker's access besides its
// checkout and role.
type sandboxAccess struct {
	// commonGitDir and gitDir are a writer's recorded Git directories.
	commonGitDir, gitDir string
	readDirectories      []string
	stateDirectories     []string
	// envFile is a writer's env file, which only the service reads.
	envFile string
}

func accessOf(d worker.Descriptor) sandboxAccess {
	return sandboxAccess{
		commonGitDir: d.CommonGitDir, gitDir: d.GitDir, readDirectories: d.ReadDirectories,
		stateDirectories: d.StateDirectories, envFile: d.EnvFile,
	}
}

// privateFiles are the worker's own files for its commands, below its
// Copilot home. The sandbox opens temp and cache one by one and nothing
// above them, so no command can replace one of them with a link and have the
// next command write where the link leads.
type privateFiles struct {
	temp, cache string
	// gitConfig replaces the user's ~/.gitconfig, which the sandbox closes:
	// git fails when it cannot read a configuration file that exists.
	gitConfig string
}

// workerGitConfig keeps git away from ~/.config/git too, whose ignore and
// attributes files it reads by default and warns about.
const workerGitConfig = "[core]\n\texcludesFile = /dev/null\n\tattributesFile = /dev/null\n"

// createPrivateFiles creates the private files in the canonical home.
func createPrivateFiles(home string) (privateFiles, error) {
	root := filepath.Join(home, "commands")
	files := privateFiles{temp: filepath.Join(root, "tmp"), cache: filepath.Join(root, "cache"), gitConfig: filepath.Join(root, "gitconfig")}
	for _, directory := range []string{files.temp, files.cache} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return privateFiles{}, fmt.Errorf("create the private directories of the Copilot CLI worker: %w", err)
		}
	}
	if err := os.WriteFile(files.gitConfig, []byte(workerGitConfig), 0o600); err != nil {
		return privateFiles{}, fmt.Errorf("write the Git configuration of the Copilot CLI worker: %w", err)
	}
	return files, nil
}

// gatherPolicyInputs resolves the paths of a worker's policy and creates its
// private files.
func gatherPolicyInputs(home, checkout string, role worker.Role, access sandboxAccess) (policyInputs, error) {
	in := policyInputs{role: role}
	var err error
	if in.home, err = sandbox.CanonicalPath(home); err != nil {
		return policyInputs{}, fmt.Errorf("resolve the Copilot CLI home: %w", err)
	}
	if in.checkout, err = sandbox.CanonicalPath(checkout); err != nil {
		return policyInputs{}, fmt.Errorf("resolve the checkout of the Copilot CLI worker: %w", err)
	}
	if in.files, err = createPrivateFiles(in.home); err != nil {
		return policyInputs{}, err
	}
	if in.gitMetadata, err = gitMetadataPaths(in.checkout, role, access); err != nil {
		return policyInputs{}, err
	}
	for _, path := range slices.Concat(access.readDirectories, sandbox.DependencyCaches(access.stateDirectories)) {
		canonical, err := sandbox.CanonicalPath(path)
		if err != nil {
			return policyInputs{}, fmt.Errorf("resolve the readable directory %s: %w", path, err)
		}
		in.readable = append(in.readable, canonical)
	}
	// ReadOnly adds the build credentials, for writers too: Copilot's
	// sandbox opens only what is listed, so a writer never had them.
	in.stores, err = sandbox.WorkerSecretStores(sandbox.WorkerReads{
		StateDirectories: access.stateDirectories, Keychains: sandbox.DenyKeychains, ReadOnly: true, DeniedFiles: []string{access.envFile},
	})
	return in, err
}

// gitMetadataPaths are the Git paths a worker reads and never writes: the
// shared Git directory, the worktree's own one and its .git pointer file. A
// writer's are recorded; a read-only worker's checkout can be a linked
// worktree too, such as a writer's under review.
func gitMetadataPaths(checkout string, role worker.Role, access sandboxAccess) ([]string, error) {
	common, own := access.commonGitDir, access.gitDir
	if common == "" || own == "" {
		if role == worker.Writing {
			return nil, errors.New("the Git metadata of the writing Copilot CLI worker's worktree is not recorded")
		}
		common, own = linkedGitDirectories(checkout)
		if common == "" {
			return nil, nil
		}
	}

	var paths []string
	for _, path := range []string{common, own, filepath.Join(checkout, ".git")} {
		canonical, err := sandbox.CanonicalPath(path)
		if err != nil {
			return nil, fmt.Errorf("resolve the Git metadata %s: %w", path, err)
		}
		paths = append(paths, canonical)
	}
	return paths, nil
}

// linkedGitDirectories returns the shared and the own Git directory of a
// linked worktree, or nothing for any other checkout. The pointer file lies
// in the checkout, so what it names counts only when Git's own records point
// back at the checkout; otherwise the pointer could open any directory.
func linkedGitDirectories(checkout string) (common, own string) {
	pointer := filepath.Join(checkout, ".git")
	if info, err := os.Lstat(pointer); err != nil || !info.Mode().IsRegular() {
		return "", ""
	}
	own = pathIn(pointer, "gitdir: ")
	common, back := pathIn(filepath.Join(own, "commondir"), ""), pathIn(filepath.Join(own, "gitdir"), "")
	if own == "" || common == "" || back != pointer || filepath.Dir(own) != filepath.Join(common, "worktrees") {
		log.Printf("Copilot CLI worker in %s: its .git file names no worktree Git knows, so git commands will not work", checkout)
		return "", ""
	}
	return common, own
}

// pathIn reads the path a Git pointer file holds behind prefix, resolved
// against the file's directory, or "".
func pathIn(file, prefix string) string {
	data, err := os.ReadFile(file)
	if err != nil || len(data) > 8192 {
		return ""
	}
	path, found := strings.CutPrefix(strings.TrimSpace(string(data)), prefix)
	if !found || path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(file), path)
	}
	canonical, err := sandbox.CanonicalPath(path)
	if err != nil {
		return ""
	}
	return canonical
}

// settingsFile holds Copilot's settings in its home, the sandbox policy
// included.
const settingsFile = "settings.json"

// continueOnAutoMode lets Copilot switch to the auto model when it hits a
// rate limit. A worker keeps the model it was started with, so it is always
// off.
const continueOnAutoMode = "continueOnAutoMode"

// writeSettings writes what a worker needs into the settings of home before
// Copilot starts and keeps the other settings. A settings file that cannot
// be read as an object is replaced.
func writeSettings(home string, policy sandboxSettings) error {
	path := filepath.Join(home, settingsFile)
	settings := map[string]any{}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if json.Unmarshal(data, &settings) != nil || settings == nil {
			log.Printf("Copilot CLI home %s: replacing the unreadable %s", home, settingsFile)
			settings = map[string]any{}
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("read the Copilot CLI settings: %w", err)
	}

	settings[continueOnAutoMode] = false
	settings["sandbox"] = policy
	// Variables set here would override the process's (workerEnvironment).
	delete(settings, "env")

	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(settings); err != nil {
		return fmt.Errorf("encode the Copilot CLI settings: %w", err)
	}
	if err := os.WriteFile(path, encoded.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write the Copilot CLI settings: %w", err)
	}
	return nil
}

// signInVariable is the one COPILOT_ variable of the service a worker's
// Copilot keeps: a token some users sign in with.
const signInVariable = "COPILOT_GITHUB_TOKEN"

// workerEnvironment is the environment of a worker's Copilot, made from the
// service's. Its commands inherit it.
func workerEnvironment(service []string, home string, files privateFiles) []string {
	// COPILOT_ALLOW_ALL approves every tool, others add plugins, skills and
	// instructions; GIT_CONFIG_ variables would name configuration files the
	// commands cannot read.
	environment := slices.DeleteFunc(sandbox.WithoutWorkerCredentials(service), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return strings.HasPrefix(name, "COPILOT_") && name != signInVariable || strings.HasPrefix(name, "GIT_CONFIG")
	})
	for i, entry := range environment {
		// Without its cache (CacheEnvironment) every git through Apple's
		// launcher takes half a second, and Copilot runs many when it starts.
		if path, found := strings.CutPrefix(entry, "PATH="); found {
			environment[i] = "PATH=" + sandbox.PathWithDeveloperTools(path)
		}
	}
	environment = append(environment, sandbox.CacheEnvironment(files.temp)...)
	environment = append(environment, sandbox.ScopedGitEnvironment()...)
	return append(environment,
		homeVariable+"="+home,
		"GOCACHE="+filepath.Join(files.cache, "go-build"),
		"GIT_CONFIG_GLOBAL="+files.gitConfig, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0",
		// The exports of a login shell would replace the variables above.
		"COPILOT_DISABLE_LOGIN_SHELL_ENV=1",
		// Copilot's own process would keep compiled code in TMPDIR, where a
		// command in the sandbox could change it (measured).
		"NODE_DISABLE_COMPILE_CACHE=1",
	)
}
