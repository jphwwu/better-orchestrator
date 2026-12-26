package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const sandboxExecutable = "/usr/bin/sandbox-exec"

type launcher struct {
	githubRead []string
	binary     string
	checkout   string
	directory  string
	profile    string
	settings   string
	env        []string
	role       worker.Role
	// projects is Claude Code's session storage, where its transcripts are.
	projects string
	// scope decides which Bash commands of a writing worker run without an
	// approval; nil for read-only workers.
	scope *sandbox.Scope
	git   sandbox.GitMetadata
	// processes finds every process of a writing worker's sandbox, and marker
	// names the directories it does it by, for the attempt's record.
	processes *sandbox.ProcessMarker
	marker    runtimeowner.Marker
	// owner is where each launch of a writer's Claude Code saves its record
	// (worker.Descriptor.OwnerDirectory); empty makes none.
	owner string
	// dependencyCaches are the dependency caches the worker may read
	// (sandbox.DependencyCaches).
	dependencyCaches []string
	// readOnlyScope is a read-only worker's scope for the commands it may
	// run in the dependency caches (sandbox.DependencyCacheCommand), or nil:
	// such a worker gets the Bash tool, and every command goes through the
	// control stream.
	readOnlyScope *sandbox.Scope

	// hostDirs are a writing worker's host sandbox directories (ADR 0009),
	// and reports, below their root, holds the reports Claude Code shows
	// through the display command. Claude Code's sandbox can write none of
	// them, so it cannot change a report; the host sandbox cannot write
	// reports either.
	hostDirs sandbox.HostDirs
	reports  string
}

func newLauncher(binary, checkout string, descriptor worker.Descriptor) (launcher, error) {
	role := string(descriptor.Role)
	if runtime.GOOS != "darwin" {
		return launcher{}, fmt.Errorf("Claude Code %s workers require the macOS filesystem sandbox", role)
	}

	if _, err := os.Stat(sandboxExecutable); err != nil {
		return launcher{}, fmt.Errorf("Claude Code %s workers require /usr/bin/sandbox-exec", role)
	}

	binary, err := filepath.Abs(binary)
	if err != nil {
		return launcher{}, err
	}

	config, err := configDirectory()
	if err != nil {
		return launcher{}, err
	}

	projects, err := resolvedPath(filepath.Join(config, "projects"))
	if err != nil {
		return launcher{}, fmt.Errorf("resolve Claude Code session storage: %w", err)
	}

	temporaryRoot, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return launcher{}, fmt.Errorf("resolve Claude Code temporary directory: %w", err)
	}

	if descriptor.Role != worker.Writing &&
		(pathsOverlap(checkout, config) || pathsOverlap(checkout, projects) || isWithin(checkout, temporaryRoot)) {
		return launcher{}, errors.New("put Claude Code configuration and TMPDIR outside the checkout to run a read-only worker")
	}

	checkouts := []string{checkout}
	if descriptor.Role == worker.Writing && descriptor.Repository != "" {
		checkouts = append(checkouts, descriptor.Repository)
	}
	granted, caches := grantedDirectories(descriptor)
	settingsRole := role
	if descriptor.Role != worker.Writing && len(caches) != 0 {
		settingsRole = readOnlyShellRole
	}
	settings, env, err := readSettings(config, settingsRole, checkouts, granted)
	if err != nil {
		return launcher{}, err
	}

	directory, err := os.MkdirTemp(temporaryRoot, sandbox.RuntimeDirectoryPrefix+"claude-")
	if err != nil {
		return launcher{}, fmt.Errorf("create Claude Code runtime directory: %w", err)
	}

	secrets, err := secretStoreRules(checkout, directory, descriptor)
	if err != nil {
		_ = os.RemoveAll(directory)
		return launcher{}, err
	}

	launch := launcher{githubRead: descriptor.GitHubRead,
		binary: binary, checkout: checkout, directory: directory, profile: readOnlySandbox(checkout, directory, config, projects) + secrets,
		settings: settings, env: env, role: descriptor.Role, dependencyCaches: caches, projects: projects,
	}
	if descriptor.Role != worker.Writing && len(caches) != 0 {
		launch.readOnlyScope = &sandbox.Scope{
			Checkout: checkout, Writable: []string{directory, projects, config}, LookPath: exec.LookPath,
			PathEntries: filepath.SplitList(os.Getenv("PATH")), DependencyCaches: caches,
			StateDirectories: descriptor.StateDirectories,
		}
	}
	if descriptor.Role == worker.Writing {
		if err := launch.prepareWriting(config, projects, descriptor, secrets); err != nil {
			launch.close()
			return launcher{}, err
		}
	}
	return launch, nil
}

// grantedDirectories returns the directories outside the checkout Claude
// Code's tools may read, the read directories and the dependency caches,
// and the caches alone. The caches are granted like read directories, but
// they are neither walked for links nor reopened in a state directory
// (sandbox.DependencyCaches).
func grantedDirectories(descriptor worker.Descriptor) (granted, caches []string) {
	caches = sandbox.DependencyCaches(descriptor.StateDirectories)
	granted = slices.Clone(descriptor.ReadDirectories)
	for _, cache := range caches {
		if !slices.Contains(granted, cache) {
			granted = append(granted, cache)
		}
	}
	return granted, caches
}

// prepareWriting gives a writing worker its process marker, host sandbox
// directories, Git metadata, writing profile and command scope. secrets are
// the profile's secret store rules (secretStoreRules).
func (l *launcher) prepareWriting(config, projects string, descriptor worker.Descriptor, secrets string) error {
	// The runtime directory identifies the worker's processes; the shared
	// probe directory next to it is outside every worker's sandbox
	// (sandbox.ProcessMarker).
	probe := filepath.Join(filepath.Dir(l.directory), "better-orchestrator-claude-probe")
	if err := os.Mkdir(probe, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	marker, err := sandbox.NewProcessMarker(l.directory, probe)
	if err != nil {
		return err
	}
	l.processes = &marker
	l.marker = runtimeowner.Marker{Writable: l.directory, Protected: probe}

	if l.hostDirs, l.reports, err = newHostDirectories(hostDirectoriesParent); err != nil {
		return err
	}
	l.hostDirs.HostAccess = descriptor.HostAccess()

	// The Git broker requires verified worktree metadata.
	var gitErr error
	l.git, gitErr = sandbox.WorktreeMetadata(l.checkout, descriptor.CommonGitDir, descriptor.GitDir, descriptor.Branch)
	l.git.MergeBase = descriptor.MergeBase
	l.git.MessageTemp = l.hostDirs.Temp
	l.git.NoCommit = descriptor.Commit.NoCommit()
	if l.profile, err = writingSandbox(l.checkout, l.directory, config, projects, descriptor); err != nil {
		return err
	}
	l.profile += secrets
	// Commands in the host sandbox write its private directories, so a
	// program found there could have been planted.
	writable := []string{l.directory, projects, config, l.hostDirs.Temp.Path(), l.hostDirs.Cache.Path()}
	l.scope = &sandbox.Scope{
		GitWritePolicy: l.git.GitWritePolicy, GitEnv: append(os.Environ(), sandbox.ScopedGitEnvironment()...), Checkout: l.checkout, Writable: writable, Commits: gitErr == nil,
		NoCommit: l.git.NoCommit,
		LookPath: exec.LookPath, PathEntries: filepath.SplitList(os.Getenv("PATH")), DependencyCaches: l.dependencyCaches,
	}
	return nil
}

// hostDirectoriesParent holds the host sandbox directories. They cannot lie
// next to the runtime directory in the user's temporary directory, which
// the host sandbox hides, and Claude Code's profile cannot write to
// /private/tmp.
const hostDirectoriesParent = "/private/tmp"

// newHostDirectories creates a writing worker's host sandbox directories
// in parent, and reports below their root. The reports'
// path goes into the display command in single quotes, so it must not
// contain one; the report files' own names are random digits.
func newHostDirectories(parent string) (sandbox.HostDirs, string, error) {
	dirs, err := sandbox.NewHostDirs(parent, sandbox.RuntimeDirectoryPrefix+"claude-host-")
	if err != nil {
		return sandbox.HostDirs{}, "", err
	}
	if strings.ContainsAny(dirs.Root, "'\n") {
		dirs.Remove()
		return sandbox.HostDirs{}, "", errors.New("the temporary directory's path cannot be quoted for the display command")
	}
	reports := filepath.Join(dirs.Root, "reports")
	if err := os.Mkdir(reports, 0700); err != nil {
		dirs.Remove()
		return sandbox.HostDirs{}, "", fmt.Errorf("create the host sandbox directories: %w", err)
	}
	return dirs, reports, nil
}

// secretStoreRules deny reading every secret store (sandbox.SecretStores)
// but the Keychains, through which Claude Code signs in, and open the
// worker's own directories in them again. Claude Code resolves links itself
// before it reads; the rules also cover the commands it runs.
func secretStoreRules(checkout, directory string, descriptor worker.Descriptor) (string, error) {
	return sandbox.WorkerSecretRules(sandbox.WorkerReads{
		StateDirectories: descriptor.StateDirectories,
		Readable:         append([]string{checkout, directory, descriptor.CommonGitDir, descriptor.GitDir}, descriptor.ReadDirectories...),
		Keychains:        sandbox.ReadKeychains,
		ReadOnly:         descriptor.Role != worker.Writing,
		DeniedFiles:      []string{descriptor.EnvFile},
	})
}

func readOnlySandbox(checkout, directory, config, projects string) string {
	const profile = `(version 1)
(allow default)
(deny file-write*)
(allow file-write* (subpath %s) %s (literal "/dev/null"))
(allow file-write-create (literal %s) (literal %s))
(deny file-write* (subpath %s))`

	return fmt.Sprintf(profile, strconv.Quote(directory), projectFolders(projects, checkout), strconv.Quote(config),
		strconv.Quote(projects), strconv.Quote(checkout)) + "\n" + sandbox.ProcessRules()
}

// maxProjectName is the length at which Claude Code cuts a project folder's
// name and appends a hash.
const maxProjectName = 200

// projectFolders returns SBPL filters for the folders Claude Code keeps the
// sessions of checkout in, and only those: the user's other projects in the
// same directory hold their memories and transcripts. Claude Code 2.1.332
// names the folder after the working directory with every character but
// letters and digits replaced by "-"; a longer name is cut to 200 characters
// followed by "-" and a hash. Both the path as given and with symbolic links
// resolved are covered.
func projectFolders(projects, checkout string) string {
	paths := []string{checkout}
	if resolved, err := filepath.EvalSymlinks(checkout); err == nil && resolved != checkout {
		paths = append(paths, resolved)
	}

	var filters []string
	for _, path := range paths {
		name := nonAlphanumeric.ReplaceAllString(path, "-")
		if len(name) <= maxProjectName {
			filters = append(filters, "(subpath "+strconv.Quote(filepath.Join(projects, name))+")")
			continue
		}
		prefix := regexp.QuoteMeta(filepath.Join(projects, name[:maxProjectName]))
		filters = append(filters, `(regex #"^`+prefix+`-[A-Za-z0-9]+(/|$)")`)
	}
	return strings.Join(filters, " ")
}

var nonAlphanumeric = regexp.MustCompile(`[^A-Za-z0-9]`)

// writingSandbox confines writes to the worktree and private runtime files.
func writingSandbox(checkout, directory, config, projects string, descriptor worker.Descriptor) (string, error) {
	if descriptor.Repository == "" || descriptor.CommonGitDir == "" {
		return "", errors.New("Claude Code writing workers require an assigned Git worktree")
	}

	// The assigned checkout is <state>/worktrees/<worker id>.
	state := filepath.Dir(filepath.Dir(checkout))
	for _, protected := range []string{descriptor.Repository, descriptor.CommonGitDir, state} {
		if pathsOverlap(protected, directory) || pathsOverlap(protected, config) || pathsOverlap(protected, projects) {
			return "", errors.New("put Claude Code configuration, projects and TMPDIR outside the repository and orchestrator state")
		}
	}
	if pathsOverlap(checkout, descriptor.Repository) || pathsOverlap(checkout, descriptor.CommonGitDir) {
		return "", errors.New("put the assigned Claude Code worktree outside the source checkout and shared Git directory")
	}

	const profile = `(version 1)
(allow default)
(deny file-write*)
(allow file-write* (subpath %s) (subpath %s) %s (literal "/dev/null"))
(allow file-write-create (literal %s) (literal %s))
(deny file-write-unlink (literal %s))
(deny network-outbound (regex #"/(tui|coordinator)[.]sock$"))`

	// A nested repository's configuration would run in git commands outside
	// the sandbox (sandbox.NestedRepository).
	rules, err := sandbox.WorkerGitRules(checkout, directory, descriptor.CommonGitDir)
	if err != nil {
		return "", err
	}
	rules += sandbox.WritingRuntimeRules()

	return fmt.Sprintf(profile, strconv.Quote(checkout), strconv.Quote(directory), projectFolders(projects, checkout),
		strconv.Quote(config), strconv.Quote(projects), strconv.Quote(directory)) + "\n" + rules, nil
}

func (l launcher) close() {
	_ = os.RemoveAll(l.directory)
	l.hostDirs.Remove()
}

// command runs Claude Code with arguments in the worker sandbox.
func (l launcher) command(ctx context.Context, arguments ...string) *exec.Cmd {
	cmd := l.process(ctx, sandboxExecutable, append([]string{"-p", l.profile, l.binary}, arguments...)...)
	cmd.Dir = l.checkout
	if l.role == worker.Writing {
		cmd.Env = append(cmd.Env, "CLAUDE_BASH_MAINTAIN_PROJECT_WORKING_DIR=1")
		cmd.Env = append(cmd.Env, sandbox.CacheEnvironment(l.directory)...)
		// Claude Code can run recognized reads in its own sandbox. Newer
		// macOS releases require the upper-case flag even with a private TMPDIR.
		cmd.Env = append(cmd.Env, "XCRUN_NOCACHE=1")
	}
	return cmd
}

// renewalPrompt is the only input of a login renewal, which runs outside the
// worker sandbox.
const renewalPrompt = "Reply with OK."

// loginRenewal serializes renewals, so that two workers whose turns failed
// at once do not renew the same login concurrently.
// A one-slot channel instead of a mutex lets a waiter give up when its
// context ends; a token in the channel means a renewal is running.
var loginRenewal = make(chan struct{}, 1)

// renewLogin runs Claude Code once outside the worker sandbox with a fixed
// prompt, so that it can renew an expired login and save it where the
// sandbox does not let it write. The call has no tools, no MCP servers, no
// hooks and no stored session. It runs in a new empty directory, not the
// runtime directory, which the worker can write, so no worker or repository
// input reaches it, project settings included. Its output is not passed on,
// because a provider's answer can echo credentials.
func (l launcher) renewLogin(ctx context.Context) error {
	select {
	case loginRenewal <- struct{}{}:
		defer func() { <-loginRenewal }()
	case <-ctx.Done():
		return ctx.Err()
	}

	directory, err := os.MkdirTemp(filepath.Dir(l.directory), sandbox.RuntimeDirectoryPrefix+"claude-renewal-")
	if err != nil {
		return fmt.Errorf("create the directory for the Claude Code login renewal: %w", err)
	}
	defer os.RemoveAll(directory)

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := l.process(ctx, l.binary, "--print", "--restricted", "--safe-mode", "--strict-mcp-config",
		"--disallowedTools", "mcp__*", "--tools", "", "--max-turns", "1", "--no-session-persistence",
		"--no-chrome", "--settings", l.settings, "--output-format", "json", renewalPrompt)
	cmd.Dir = directory
	// The last value of a variable wins.
	cmd.Env = append(cmd.Env, "TMPDIR="+directory, "CLAUDE_CODE_TMPDIR="+directory)
	output, err := cmd.Output()

	var result struct {
		IsError bool `json:"is_error"`
	}
	if err != nil || json.Unmarshal(output, &result) != nil || result.IsError {
		return errors.New("renewing the Claude Code login outside the worker sandbox failed")
	}
	return nil
}

// process returns a command in its own process group with the worker's
// environment, which a cancellation ends as a whole.
func (l launcher) process(ctx context.Context, path string, arguments ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, arguments...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}

		return err
	}

	env := sandbox.RuntimeEnvironment("CLAUDE_CONFIG_DIR")
	// The env block of the user's settings could name the SSH agent too.
	env = append(env, sandbox.WithoutWorkerCredentials(l.env)...)
	// Claude Code keeps its own temporary files under CLAUDE_CODE_TMPDIR, by
	// default /tmp/claude-<uid>, which the sandbox does not allow.
	cmd.Env = append(env, "TMPDIR="+l.directory, "CLAUDE_CODE_TMPDIR="+l.directory, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"GIT_OPTIONAL_LOCKS=0")
	cmd.Env = append(cmd.Env, sandbox.ScopedGitEnvironment()...)

	return cmd
}

type authStatus struct {
	LoggedIn    bool
	APIProvider string
	AuthMethod  string
}

func (s authStatus) provider() string {
	switch s.APIProvider {
	case "firstParty":
		return "anthropic"
	case "bedrock", "vertex", "foundry":
		return s.APIProvider
	default:
		return ""
	}
}

func (s authStatus) subscription(env []string) bool {
	if !s.LoggedIn || s.APIProvider != "firstParty" || s.AuthMethod != "claude.ai" {
		return false
	}

	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN":
			if value != "" {
				return false
			}
		case "ANTHROPIC_BASE_URL":
			if value != "" && strings.TrimRight(value, "/") != "https://api.anthropic.com" {
				return false
			}
		}
	}

	return true
}

// start starts a command of the worker sandbox. For a writer with an owner
// directory, the command first gets a record of its own, and it runs only after
// the record names its process group and start time (runtimeowner.Attempt.Start):
// sandbox-exec has no sandbox before it applies the profile, so the sandbox
// marker cannot find it until then. The returned release removes the record
// after the command was waited for, and only if the evidence shows nothing of
// the group runs; otherwise the record stays and the next service settles it.
// Without a record the command does not start.
func (l launcher) start(cmd *exec.Cmd) (release func(), err error) {
	if l.owner == "" || l.processes == nil {
		return func() {}, cmd.Start()
	}
	attempt, err := runtimeowner.Begin(l.owner, "claude-code", nil, true)
	if err != nil {
		return nil, err
	}
	if err := attempt.Start(cmd); err != nil {
		return nil, err
	}
	return func() {
		if err := attempt.ReleaseIfEnded(); err != nil {
			log.Printf("Claude Code worker in %s: the record of a launch stays: %v", l.checkout, err)
		}
	}, nil
}

// output runs cmd to its end and returns its standard output, like
// exec.Cmd.Output, through start.
func (l launcher) output(cmd *exec.Cmd) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout = &out
	release, err := l.start(cmd)
	if err != nil {
		return nil, err
	}
	err = cmd.Wait()
	release()
	return out.Bytes(), err
}

func (l launcher) verify(ctx context.Context, role worker.Role) (authStatus, error) {
	version, err := l.output(l.command(ctx, "--version"))
	if err != nil {
		return authStatus{}, fmt.Errorf("could not start Claude Code in the %s sandbox; check the installation and sandbox support", role)
	}

	if !verifyVersion(string(version)) {
		return authStatus{}, fmt.Errorf("incompatible Claude Code version; install 2.1.332 or a later 2.1 patch for %s workers", role)
	}

	output, err := l.output(l.command(ctx, "--restricted", "--safe-mode", "auth", "status", "--json"))
	var status authStatus

	if json.Unmarshal(output, &status) != nil {
		return authStatus{}, errors.New("could not check authentication; run claude auth status to verify your Claude Code setup")
	}

	if !status.LoggedIn || err != nil {
		return authStatus{}, errors.New(loginError)
	}

	return status, nil
}

func verifyVersion(raw string) bool {
	version, _, _ := strings.Cut(strings.TrimSpace(raw), " ")
	patch, matching := strings.CutPrefix(version, "2.1.")
	number, err := strconv.Atoi(patch)
	return matching && err == nil && number >= 332
}

func configDirectory() (string, error) {
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if config == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("locate Claude Code configuration: %w", err)
		}

		config = filepath.Join(home, ".claude")
	}

	if !filepath.IsAbs(config) {
		return "", errors.New("set CLAUDE_CONFIG_DIR to an absolute path for a Claude Code worker")
	}

	directory, err := resolvedPath(filepath.Clean(config))
	if err != nil {
		return "", fmt.Errorf("resolve Claude Code configuration: %w", err)
	}

	return directory, nil
}

func resolvedPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}

	parent, err := resolvedPath(filepath.Dir(path))
	if err != nil {
		return "", err
	}

	return filepath.Join(parent, filepath.Base(path)), nil
}

func pathsOverlap(first, second string) bool {
	return isWithin(first, second) || isWithin(second, first)
}

func isWithin(parent, path string) bool {
	relative, err := filepath.Rel(parent, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// readOnlyShellRole is the settings role of a read-only worker with the
// Bash tool for the dependency caches.
const readOnlyShellRole = "read-only-shell"

func readSettings(config, role string, checkouts, readDirectories []string) (string, []string, error) {
	settings := struct {
		Model             string              `json:"model,omitempty"`
		Permissions       map[string][]string `json:"permissions,omitempty"`
		DisableAllHooks   bool                `json:"disableAllHooks"`
		AutoMemoryEnabled bool                `json:"autoMemoryEnabled"`
		// UseAutoModeDuringPlan is false for a read-only worker with Bash,
		// so every command in plan mode reaches the permission prompt.
		UseAutoModeDuringPlan *bool `json:"useAutoModeDuringPlan,omitempty"`
	}{DisableAllHooks: true}

	if role == string(worker.Writing) {
		// Send even a Git invocation the CLI considers safe through the
		// control stream so that the broker can return its result.
		settings.Permissions = map[string][]string{"ask": {"Bash(git add:*)", "Bash(git commit:*)"}}
	}
	if role == readOnlyShellRole {
		// Every command of a read-only worker goes through the control
		// stream, also one the CLI considers safe: Better Orchestrator runs
		// the dependency cache reads itself and refuses everything else.
		settings.Permissions = map[string][]string{"ask": {"Bash"}}
		settings.UseAutoModeDuringPlan = new(bool)
		role = string(worker.ReadOnly)
	}
	if len(readDirectories) != 0 {
		// Claude Code reads outside its working directory only in
		// directories added to its permissions. The sandbox profile already
		// lets the worker read; this lets its Read, Glob and Grep tools. An
		// added directory is a working directory, where a writer's
		// acceptEdits mode would apply edits without asking, so an Edit
		// rule, which covers every tool that writes files, denies them. The
		// writer's profile refuses the write in any case.
		if settings.Permissions == nil {
			settings.Permissions = map[string][]string{}
		}
		settings.Permissions["additionalDirectories"] = readDirectories
		for _, directory := range readDirectories {
			// Claude Code's permission rules write an absolute path with a
			// leading "//"; "/path" would be relative to the settings file.
			settings.Permissions["deny"] = append(settings.Permissions["deny"], "Edit(/"+directory+"/**)")
		}
	}

	path, err := resolvedPath(filepath.Join(config, "settings.json"))
	if err != nil {
		return "", nil, fmt.Errorf("resolve Claude Code user settings: %w", err)
	}
	for _, checkout := range checkouts {
		if isWithin(checkout, path) {
			return "", nil, fmt.Errorf("put Claude Code user settings outside the checkout to run a %s worker", role)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", nil, fmt.Errorf("read Claude Code user settings: %w", err)
	}

	var env []string
	if err == nil {
		var user struct {
			Model string
			Env   map[string]json.RawMessage
		}
		if json.Unmarshal(data, &user) != nil {
			return "", nil, errors.New("fix Claude Code user settings.json so the worker can use its configured model and provider")
		}

		settings.Model = user.Model
		for key, raw := range user.Env {
			if !providerEnvironment(key) {
				continue
			}

			var value string
			if json.Unmarshal(raw, &value) == nil {
				env = append(env, key+"="+value)
			}
		}
	}

	options, err := json.Marshal(settings)
	return string(options), env, err
}

// Restricted mode skips the user settings. Restore provider configuration in
// the process environment so secrets stay out of the command-line arguments.
func providerEnvironment(key string) bool {
	switch key {
	case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS",
		"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_PROFILE",
		"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_MODEL", "ANTHROPIC_SMALL_FAST_MODEL",
		"ANTHROPIC_DEFAULT_FABLE_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
		"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_SKIP_BEDROCK_AUTH", "ANTHROPIC_BEDROCK_BASE_URL",
		"AWS_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_BEARER_TOKEN_BEDROCK",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
		"CLAUDE_CODE_USE_MANTLE", "CLAUDE_CODE_SKIP_MANTLE_AUTH", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL",
		"CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_SKIP_VERTEX_AUTH", "ANTHROPIC_VERTEX_BASE_URL",
		"ANTHROPIC_VERTEX_PROJECT_ID", "CLOUD_ML_REGION", "GOOGLE_APPLICATION_CREDENTIALS",
		"CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_SKIP_FOUNDRY_AUTH", "ANTHROPIC_FOUNDRY_BASE_URL",
		"ANTHROPIC_FOUNDRY_RESOURCE", "ANTHROPIC_FOUNDRY_API_KEY", "ANTHROPIC_FOUNDRY_AUTH_TOKEN",
		"CLAUDE_CODE_USE_ANTHROPIC_AWS", "ANTHROPIC_AWS_API_KEY", "ANTHROPIC_AWS_BASE_URL", "ANTHROPIC_AWS_WORKSPACE_ID",
		"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD", "ANTHROPIC_GOOGLE_CLOUD_BASE_URL",
		"ANTHROPIC_GOOGLE_CLOUD_LOCATION", "ANTHROPIC_GOOGLE_CLOUD_PROJECT", "ANTHROPIC_GOOGLE_CLOUD_WORKSPACE_ID",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "NODE_EXTRA_CA_CERTS":
		return true
	default:
		return false
	}
}
