package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// sandboxAccess is what an open knows about the worker's access besides its
// checkout and role.
type sandboxAccess struct {
	projectOnly bool
	// commonGitDir and gitDir are a writer's recorded Git directories.
	commonGitDir, gitDir string
	readDirectories      []string
	stateDirectories     []string
	// envFile is a writer's env file, which only the service reads.
	envFile string
	// branch, mergeBase and noCommit limit what a writer's Git tool does.
	branch, mergeBase string
	noCommit          bool
}

func accessOf(d worker.Descriptor) sandboxAccess {
	return sandboxAccess{
		projectOnly:  d.ProjectOnly,
		commonGitDir: d.CommonGitDir, gitDir: d.GitDir, readDirectories: d.ReadDirectories,
		stateDirectories: d.StateDirectories, envFile: d.EnvFile,
		branch: d.Branch, mergeBase: d.MergeBase, noCommit: d.Commit.NoCommit(),
	}
}

// privateFiles are the worker's own files for its commands: temp in the
// process's temporaryDirectory, the others below the worker's Copilot home.
// The sandbox opens temp and cache one by one. Their parents are not opened
// and not writable for anyone while Copilot runs, so no command can remove
// one of them and put a link in its place: Copilot resolves the paths again
// for every command, and the next one would write where the link leads
// (measured).
type privateFiles struct {
	temp, cache string
	// gitConfig replaces the user's ~/.gitconfig, which the sandbox closes:
	// git fails when it cannot read a configuration file that exists.
	gitConfig string
}

// workerGitConfig keeps git away from ~/.config/git too, whose ignore and
// attributes files it reads by default and warns about.
const workerGitConfig = "[core]\n\texcludesFile = /dev/null\n\tattributesFile = /dev/null\n"

// commandsDirectory holds the privateFiles of a Copilot home.
const commandsDirectory = "commands"

// createPrivateFiles creates the private files in the canonical home, for a
// process whose temporary directory is temp. No Copilot of this home may run.
// It refuses a file or directory that is not what an earlier start left, such
// as a link.
func createPrivateFiles(home, temp string) (privateFiles, error) {
	root := filepath.Join(home, commandsDirectory)
	files := privateFiles{temp: temp, cache: filepath.Join(root, "cache"), gitConfig: filepath.Join(root, "gitconfig")}
	err := ensureDirectory(root)
	if err == nil {
		err = os.Chmod(root, 0o700)
	}
	if err == nil {
		err = errors.Join(ensureDirectory(files.cache), replaceFile(files.gitConfig, []byte(workerGitConfig)))
	}
	if err == nil {
		err = os.Chmod(root, 0o500)
	}
	// Again behind the closed parent, where nothing can replace it.
	if err == nil {
		err = ensureDirectory(files.cache)
	}
	if err != nil {
		return privateFiles{}, fmt.Errorf("prepare the private files of the Copilot CLI worker: %w", err)
	}
	return files, nil
}

// ensureDirectory creates a directory and accepts an existing one, but no
// link to one.
func ensureDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		// A closed parent refuses the call before it looks for path.
		if _, missing := os.Lstat(path); missing != nil {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err == nil && !info.IsDir() {
		err = fmt.Errorf("%s is not a directory of the worker's own", path)
	}
	return err
}

// replaceFile writes a file of the service in one step. An existing one must
// be a regular file.
func replaceFile(path string, data []byte) error {
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-")
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
}

// readRegularFile reads at most limit bytes of a regular file. It follows no
// link and does not wait for a writer of a pipe.
func readRegularFile(path string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%s is not a regular file of at most %d bytes", path, limit)
	}
	return io.ReadAll(io.LimitReader(file, limit))
}

// prepareHome creates a worker's home if it is missing and reports whether
// it did. The home is a directory below one of the state directories, and
// neither it nor the directory of the homes may be a link.
func prepareHome(home string, stateDirectories []string) (created bool, err error) {
	canonical, err := sandbox.CanonicalPath(home)
	if err != nil {
		return false, fmt.Errorf("resolve the Copilot CLI home: %w", err)
	}
	if !slices.ContainsFunc(stateDirectories, func(directory string) bool {
		root, err := sandbox.CanonicalPath(directory)
		return err == nil && root != canonical && contains(root, canonical)
	}) {
		return false, fmt.Errorf("the Copilot CLI home %s does not lie in the service's state directory", home)
	}

	if err := os.MkdirAll(filepath.Dir(filepath.Dir(home)), 0o700); err != nil {
		return false, fmt.Errorf("create the Copilot CLI home: %w", err)
	}
	if err := ensureDirectory(filepath.Dir(home)); err != nil {
		return false, fmt.Errorf("create the Copilot CLI home: %w", err)
	}
	// Only the open whose call made the home may remove it again.
	created = os.Mkdir(home, 0o700) == nil
	if err := ensureDirectory(home); err != nil {
		return false, fmt.Errorf("create the Copilot CLI home: %w", err)
	}
	return created, nil
}

// RemoveScratch removes the throwaway homes and checkouts a crash left in
// the scratch directory. A home whose Copilot still runs stays. A link in
// place of the scratch directory is removed and not followed.
func RemoveScratch(scratch string) error {
	if info, err := os.Lstat(scratch); err == nil && !info.IsDir() {
		return os.Remove(scratch)
	}
	entries, err := os.ReadDir(scratch)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		err = errors.Join(err, removeCopilotHome(filepath.Join(scratch, entry.Name())))
	}
	if err != nil {
		return err
	}
	return os.Remove(scratch)
}

// removeCopilotHome removes a home with its private files, whose directory
// createPrivateFiles closed. It refuses while the home's Copilot or a command of
// it runs, which could otherwise swap those files. A link in place of the home is removed
// and not followed.
func removeCopilotHome(home string) error {
	if info, err := os.Lstat(home); err == nil && !info.IsDir() {
		return os.Remove(home)
	}
	defer lockHome(home)()
	record, err := recordedProcess(home)
	if err != nil {
		return err
	}
	if record.running() {
		return fmt.Errorf("the Copilot CLI process group %d still uses %s", record.group, home)
	}
	if err := confirmPreviousCommands(context.Background(), home, record); err != nil {
		return err
	}
	root := filepath.Join(home, commandsDirectory)
	if info, err := os.Lstat(root); err == nil && info.IsDir() {
		if err := os.Chmod(root, 0o700); err != nil {
			return err
		}
	}
	return removeTree(home)
}

// gatherPolicyInputs resolves the paths of a worker's policy, creates its
// private files and closes temporary, the process's temporary directory. A
// writer's worktree gets its agent settings directories.
func gatherPolicyInputs(home string, temporary temporaryDirectory, checkout string, role worker.Role, access sandboxAccess, release string) (policyInputs, error) {
	in := policyInputs{role: role, release: release}
	var err error
	if in.home, err = sandbox.CanonicalPath(home); err != nil {
		return policyInputs{}, fmt.Errorf("resolve the Copilot CLI home: %w", err)
	}
	if in.checkout, err = sandbox.CanonicalPath(checkout); err != nil {
		return policyInputs{}, fmt.Errorf("resolve the checkout of the Copilot CLI worker: %w", err)
	}
	temp, err := sandbox.CanonicalPath(temporary.dir.Path())
	if err != nil {
		return policyInputs{}, fmt.Errorf("resolve the temporary directory of the Copilot CLI worker: %w", err)
	}
	if in.files, err = createPrivateFiles(in.home, temp); err != nil {
		return policyInputs{}, err
	}
	build, err := sandbox.NewBuildAccess(sandbox.BuildDirectories{
		Temp: in.files.temp, Cache: in.files.cache, Settings: temporary.root, State: access.stateDirectories, ProjectOnly: access.projectOnly,
	})
	if err != nil {
		return policyInputs{}, fmt.Errorf("find the toolchains for the Copilot CLI worker: %w", err)
	}
	in.environment = build.Environment
	if err := temporary.close(); err != nil {
		return policyInputs{}, fmt.Errorf("close the temporary directory of the Copilot CLI worker: %w", err)
	}

	if access.projectOnly && in.checkout != checkout {
		return policyInputs{}, errors.New("project_only: checkout changed; start in a canonical checkout")
	}
	if in.gitMetadata, err = gitMetadataPaths(in.checkout, role, access); err != nil {
		return policyInputs{}, err
	}
	if role == worker.Writing {
		if err := checkWorktreeParent(in.checkout); err != nil {
			return policyInputs{}, err
		}
		if in.agentSettings, err = prepareAgentSettings(in.checkout); err != nil {
			return policyInputs{}, err
		}
	}
	if in.systemReads, err = systemReads(in.release); err != nil {
		return policyInputs{}, err
	}
	// ReadOnly adds the build credentials, for writers too: Copilot's
	// sandbox opens only what is listed, so a writer never had them.
	in.stores, err = sandbox.WorkerSecretStores(sandbox.WorkerReads{
		StateDirectories: access.stateDirectories, Keychains: sandbox.DenyKeychains, ReadOnly: true,
		DeniedFiles: slices.Concat(userGitConfigFiles(), sandbox.ReadableCredentialFiles(), []string{access.envFile}),
	})
	if err != nil {
		return policyInputs{}, err
	}
	for _, path := range access.readDirectories {
		canonical, exists, err := existingPath(path)
		if err != nil {
			return policyInputs{}, fmt.Errorf("resolve the readable directory %s: %w", path, err)
		}
		if access.projectOnly && (!exists || canonical != path) {
			return policyInputs{}, fmt.Errorf("project_only: read path %q changed; start with its canonical directory", path)
		}
		if exists {
			in.readable = append(in.readable, canonical)
		}
	}
	in.readable = append(in.readable, buildPaths(build.Read, in)...)
	return in, nil
}

// existingPath resolves a path. Copilot would only note that it cannot open
// one that does not exist.
func existingPath(path string) (canonical string, exists bool, err error) {
	canonical, err = sandbox.CanonicalPath(path)
	if err != nil {
		return "", false, err
	}
	_, err = os.Stat(canonical)
	return canonical, !errors.Is(err, fs.ErrNotExist), nil
}

// buildPaths are the toolchains and caches the policy can open. They come from
// the user's environment, so one that would open more than itself is left out
// instead of failing the start: one that contains or lies in a credential
// store or a state directory, also where the policy would deny the store. One
// inside the checkout keeps the access the checkout has.
func buildPaths(paths []string, in policyInputs) []string {
	userHome, err := os.UserHomeDir()
	if err == nil {
		userHome, err = sandbox.CanonicalPath(userHome)
	}
	var closed []string
	if err == nil {
		closed, err = sandbox.CredentialStores()
	}
	if err != nil {
		log.Printf("Copilot CLI worker in %s: its builds read no toolchain: %v", in.checkout, err)
		return nil
	}
	for _, store := range in.stores {
		closed = append(closed, store.Path)
	}
	var usable []string
	for _, path := range paths {
		canonical, exists, err := existingPath(path)
		if err == nil && (!exists || contains(in.checkout, canonical)) {
			continue
		}
		if err == nil && (contains(canonical, userHome) || contains(canonical, in.checkout)) {
			err = errors.New("it contains the home directory or the checkout")
		}
		if err == nil {
			err = checkGrant(canonical, in)
		}
		for _, store := range closed {
			if err == nil && (contains(canonical, store) || contains(store, canonical)) {
				err = fmt.Errorf("it overlaps %s", store)
			}
		}
		if err != nil {
			log.Printf("Copilot CLI worker in %s: its builds do not read %s: %v", in.checkout, path, err)
			continue
		}
		usable = append(usable, canonical)
	}
	return usable
}

// userGitConfigFiles are the user's Git configuration files, which can hold
// credentials. The denial follows a link, so a file kept in a dotfiles
// directory is denied there. Files a configuration includes are not found.
func userGitConfigFiles() []string {
	var files []string
	if path := os.Getenv("GIT_CONFIG_GLOBAL"); filepath.IsAbs(path) && path != os.DevNull {
		files = append(files, path)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return files
	}
	files = append(files, filepath.Join(home, ".gitconfig"))
	for _, config := range []string{filepath.Join(home, ".config"), os.Getenv("XDG_CONFIG_HOME")} {
		if filepath.IsAbs(config) {
			files = append(files, filepath.Join(config, "git", "config"), filepath.Join(config, "git", "credentials"))
		}
	}
	return files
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
		if access.projectOnly && path != canonical {
			return nil, fmt.Errorf("project_only: Git metadata %q changed; start in a checkout without linked metadata", path)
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
	if own = pathIn(pointer, "gitdir: "); own != "" {
		common = pathIn(filepath.Join(own, "commondir"), "")
	}
	if common == "" || filepath.Dir(own) != filepath.Join(common, "worktrees") || pathIn(filepath.Join(own, "gitdir"), "") != pointer {
		log.Printf("Copilot CLI worker in %s: its .git file names no worktree Git knows, so git commands will not work", checkout)
		return "", ""
	}
	return common, own
}

// pathIn reads the path a Git pointer file holds behind prefix, resolved
// against the file's directory, or "".
func pathIn(file, prefix string) string {
	data, err := readRegularFile(file, 8192)
	if err != nil {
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
// Copilot starts and keeps the other settings. A settings file that holds no
// object is replaced; one that is no regular file is refused.
func writeSettings(home string, policy sandboxSettings) error {
	path := filepath.Join(home, settingsFile)
	settings := map[string]any{}
	data, err := readRegularFile(path, 1<<20)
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
	if err := replaceFile(path, encoded.Bytes()); err != nil {
		return fmt.Errorf("write the Copilot CLI settings: %w", err)
	}
	return nil
}

// inheritedEnvironment is what a worker's Copilot takes from the service's
// environment. Its commands inherit all of it, so the list is the one of the
// other runtimes: no token, no Git variable and no COPILOT_ variable, of
// which one approves every tool and others add plugins and instructions.
func inheritedEnvironment() []string {
	environment := sandbox.RuntimeEnvironment("")
	for i, entry := range environment {
		// Without its cache (CacheEnvironment) every git through Apple's
		// launcher takes half a second, and Copilot runs many when it starts.
		if path, found := strings.CutPrefix(entry, "PATH="); found {
			environment[i] = "PATH=" + sandbox.PathWithDeveloperTools(path)
		}
	}
	if os.Getenv("SDKROOT") == "" {
		environment = slices.DeleteFunc(environment, func(entry string) bool { return entry == "SDKROOT=" })
		if sdk := sandbox.SDKRootWithDeveloperTools(os.Getenv("PATH")); sdk != "" {
			environment = append(environment, "SDKROOT="+sdk)
		}
	}
	return environment
}

// workerEnvironment is the environment of a worker's Copilot. build are the
// variables of its builds (sandbox.BuildAccess).
func workerEnvironment(home string, files privateFiles, build []string) []string {
	environment := append(inheritedEnvironment(), "TMPDIR="+files.temp)
	environment = append(environment, build...)
	environment = append(environment, sandbox.ScopedGitEnvironment()...)
	return append(environment,
		homeVariable+"="+home,
		// The system configuration is denied (sandbox.ReadableCredentialFiles),
		// and git stops at one it may not read.
		"GIT_CONFIG_GLOBAL="+files.gitConfig, "GIT_CONFIG_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0",
		// The exports of a login shell would replace the variables above.
		"COPILOT_DISABLE_LOGIN_SHELL_ENV=1",
		// Copilot's own process would keep compiled code in TMPDIR, where a
		// command in the sandbox could change it (measured).
		"NODE_DISABLE_COMPILE_CACHE=1",
	)
}
