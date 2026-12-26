package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/runtimeowner"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const sandboxExecutable = "/usr/bin/sandbox-exec"
const writingAgent = "better-orchestrator-writing"
const readOnlyAgent = "better-orchestrator-read-only"

type WorkerPolicy struct {
	GitHubRead []string
	Checkout   string
	// ReadDirectories are directories outside the checkout the worker may
	// read but not write: its read paths and, for a read-only worker started
	// with diff_base, the diff snapshot.
	ReadDirectories []string
	// DependencyCaches are the dependency caches every worker may read
	// (sandbox.DependencyCaches). They are granted like ReadDirectories in
	// OpenCode's own permissions but, unlike read paths, are not walked for
	// links and do not reopen anything in a state directory.
	DependencyCaches []string
	// StateDirectories are the service's state directories, which the
	// profile denies reading apart from the checkout and ReadDirectories
	// (sandbox.SecretStores).
	StateDirectories []string
	// EnvFile and LocalhostPorts are a writer's env file and localhost
	// ports, for its commands in the host sandbox; the profile denies
	// reading the env file.
	EnvFile        string
	LocalhostPorts []int
	SourceCheckout string
	CommonGitDir   string
	AskApprovals   bool
	// Commit is the writer's commit option (worker.CommitAuto or
	// worker.CommitNever) and CommitConvention the profile's convention for a
	// writer that commits; both reach the charter.
	Commit           worker.CommitMode
	CommitConvention string
	// InstructionsCommit is the commit a writing worker's checkout was
	// created from. Its AGENTS.md is the repository's, unlike the file in
	// the checkout, which the worker itself may have edited.
	InstructionsCommit string
	// Branch is the Git branch the orchestrator created for a writing
	// worker; the worker charter pins the worker to it.
	Branch string
	// Git is the verified metadata of the writing worker's worktree. When
	// valid, Better Orchestrator can commit on its branch.
	Git sandbox.GitMetadata
	// OwnerDirectory is where a writer's start attempt saves its record
	// (worker.Descriptor.OwnerDirectory).
	OwnerDirectory string
}

func (p WorkerPolicy) writing() bool {
	return p.SourceCheckout != ""
}

// hasShell reports whether the worker runs shell commands at all: a writer,
// or a read-only worker with dependency caches to look into.
func (p WorkerPolicy) hasShell() bool {
	return p.writing() || len(p.DependencyCaches) != 0
}

// commits reports whether the broker has verified worktree metadata.
func (p WorkerPolicy) commits() bool {
	return p.writing() && p.Git.Validate() == nil
}

type workerLaunch struct {
	credentials []string
	process     *exec.Cmd
	directory   string
	cleanup     func()
	model       string
	provider    string
	// processes finds every process of a writing worker's sandbox.
	processes *sandbox.ProcessMarker
	// attempt is the record of this start, which names the sandbox before
	// anything runs in it; nil without an OwnerDirectory.
	attempt *runtimeowner.Attempt
	// hostDirs are a writing worker's host sandbox directories (ADR 0009),
	// which OpenCode's profile cannot write.
	hostDirs sandbox.HostDirs
	// shellTool reports that this OpenCode release calls Better
	// Orchestrator's shell tool and the worker has a shell (shell_tool.go).
	shellTool bool
}

func sandboxedCommand(ctx, startup context.Context, policy WorkerPolicy, model, effort string) (workerLaunch, error) {
	binary := os.Getenv("BETTER_ORCHESTRATOR_OPENCODE")
	if binary == "" {
		binary = "opencode"
	}
	binary, err := exec.LookPath(binary)
	if err != nil {
		return workerLaunch{}, errors.New("Install OpenCode 2.4 or 2.5 or set BETTER_ORCHESTRATOR_OPENCODE to its executable")
	}

	if runtime.GOOS != "darwin" {
		return workerLaunch{}, errors.New("OpenCode workers require the macOS filesystem sandbox")
	}

	if _, err := os.Stat(sandboxExecutable); err != nil {
		return workerLaunch{}, errors.New("OpenCode workers require /usr/bin/sandbox-exec")
	}

	login, err := findLoginFiles(policy)
	if err != nil {
		return workerLaunch{}, err
	}

	parent := ""
	if policy.writing() {
		parent = "/private/tmp"
	}

	directory, err := os.MkdirTemp(parent, sandbox.RuntimeDirectoryPrefix+"opencode-")
	if err != nil {
		return workerLaunch{}, fmt.Errorf("create OpenCode runtime directory: %w", err)
	}

	cleanup := func() { _ = os.RemoveAll(directory) }
	var hostDirs sandbox.HostDirs
	if policy.writing() {
		// The name starts like a runtime directory's, so no OpenCode
		// profile can read the host directories, and lies outside every
		// one, so none can write them.
		hostDirs, err = sandbox.NewHostDirs(parent, sandbox.RuntimeDirectoryPrefix+"opencode-host-")
		if err != nil {
			_ = os.RemoveAll(directory)
			return workerLaunch{}, err
		}
		hostDirs.HostAccess = policy.hostAccess()
		cleanup, err = guardRuntimeDirectory(directory, hostDirs.Root)
		if err != nil {
			_ = os.RemoveAll(directory)
			hostDirs.Remove()
			return workerLaunch{}, err
		}
	}

	process, err := commandInSandbox(ctx, binary, directory, policy, login)
	if err != nil {
		cleanup()
		return workerLaunch{}, err
	}

	var processes *sandbox.ProcessMarker
	var attempt *runtimeowner.Attempt
	if policy.writing() {
		marker, names, err := processMarker(directory)
		if err != nil {
			cleanup()
			return workerLaunch{}, err
		}
		processes = &marker
		// Before the first command runs in the sandbox, and none runs
		// without the record. The ACP process that follows is named by
		// attempt.Start.
		if policy.OwnerDirectory != "" {
			if attempt, err = runtimeowner.Begin(policy.OwnerDirectory, "opencode", &names, true); err != nil {
				cleanup()
				return workerLaunch{}, err
			}
		}
	}
	// abandon ends a start that failed. The record stays unless nothing of the
	// sandbox runs, so a later service settles it.
	abandon := func() {
		if attempt != nil && processes != nil {
			if _, endErr := processes.EndProcesses(nil); endErr == nil {
				_ = attempt.Release()
			}
		}
		cleanup()
	}

	shellTool, err := verifyVersion(startup, process)
	if err != nil {
		abandon()
		return workerLaunch{}, err
	}

	var provider string
	var credentials []string
	if policy.writing() {
		model, provider, err = restrictWritingCredentials(startup, process, policy, model, effort, login, &credentials)
		if err != nil {
			abandon()
			return workerLaunch{}, err
		}
	}

	return workerLaunch{
		credentials: credentials, process: process, directory: directory, cleanup: cleanup, model: model, provider: provider, processes: processes,
		attempt:  attempt,
		hostDirs: hostDirs, shellTool: shellTool && policy.hasShell(),
	}, nil
}

// processMarker identifies the processes of a writing worker's sandbox by
// its runtime directory. The shared probe directory next to it is outside
// every worker's sandbox (sandbox.ProcessMarker).
func processMarker(directory string) (sandbox.ProcessMarker, runtimeowner.Marker, error) {
	base, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return sandbox.ProcessMarker{}, runtimeowner.Marker{}, err
	}
	probe := filepath.Join(filepath.Dir(base), "better-orchestrator-opencode-probe")
	if err := os.Mkdir(probe, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return sandbox.ProcessMarker{}, runtimeowner.Marker{}, err
	}
	marker, err := sandbox.NewProcessMarker(base, probe)
	return marker, runtimeowner.Marker{Writable: base, Protected: probe}, err
}

// The process and its children inherit the filesystem limit independently of
// OpenCode's tool permissions.
func commandInSandbox(ctx context.Context, binary, directory string, policy WorkerPolicy, login loginFiles) (*exec.Cmd, error) {
	base, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, fmt.Errorf("resolve OpenCode runtime directory: %w", err)
	}
	if isWithin(policy.Checkout, base) {
		return nil, errors.New("set TMPDIR outside the checkout to run an OpenCode worker")
	}

	if policy.writing() && (isWithin(policy.SourceCheckout, base) || isWithin(filepath.Dir(policy.Checkout), base)) {
		return nil, errors.New("move the source checkout and worktrees outside the OpenCode temporary directory")
	}

	binary, err = filepath.Abs(binary)
	if err != nil {
		return nil, err
	}

	profile := `(version 1)
(allow default)
(deny file-write*)
(allow file-write* (literal "/dev/null") (subpath ` + strconv.Quote(base) + `))
(deny network-bind)
(allow network-bind (local ip "localhost:*"))
`
	// Other writing workers have private profiles under the same temporary root.
	profile += `(deny file-read-data (regex #"^/private/tmp/better-orchestrator-opencode-"))` + "\n"
	profile += "(allow file-read-data (subpath " + strconv.Quote(base) + "))\n"
	// OpenCode reads through links wherever they lead, so only the
	// operating system keeps it out of the secret stores, also through a
	// link in the checkout or a read path.
	secrets, err := secretStoreRules(policy, base)
	if err != nil {
		return nil, err
	}
	profile += secrets
	if policy.writing() {
		// The runtime directory identifies the worker's processes
		// (sandbox.ProcessMarker), so the worker must not move it away.
		profile += "(deny file-write-unlink (literal " + strconv.Quote(base) + "))\n"
		profile += "(allow file-write* (subpath " + strconv.Quote(policy.Checkout) + "))\n"
		rules, err := sandbox.WorkerGitRules(policy.Checkout, base, policy.CommonGitDir)
		if err != nil {
			return nil, err
		}
		profile += rules + sandbox.WritingRuntimeRules()
	} else {
		profile += sandbox.ProcessRules()
	}

	credentials := filepath.Join(base, "data", "opencode", "opencode.db")
	if policy.writing() {
		profile += protectLoginFiles(login)
		profile += `(deny network-outbound (regex #"/(tui|coordinator)[.]sock$"))` + "\n"
	} else if login.database != "" {
		credentials = login.database
		// OpenCode 2 stores provider logins with its service state. Keep its native
		// SQLite database so refresh tokens remain synchronized with OpenCode.
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			profile += "(allow file-write* (literal " + strconv.Quote(credentials+suffix) + "))\n"
		}
	} else if login.legacy != "" {
		directory := filepath.Dir(credentials)
		if err := os.MkdirAll(directory, 0700); err != nil {
			return nil, err
		}
		if err := os.Symlink(login.legacy, filepath.Join(directory, "auth.json")); err != nil {
			return nil, err
		}
	}

	config, err := workerConfig(policy)
	if err != nil {
		return nil, err
	}

	process := exec.CommandContext(ctx, sandboxExecutable, "-p", profile, binary, "acp")
	process.Dir = base
	process.Env = append(sandbox.WithoutWorkerCredentials(os.Environ()),
		"TMPDIR="+base,
		"XDG_DATA_HOME="+filepath.Join(base, "data"),
		"XDG_STATE_HOME="+filepath.Join(base, "state"),
		"XDG_CACHE_HOME="+filepath.Join(base, "cache"),
		"OPENCODE_DB="+credentials,
		"OPENCODE_CONFIG_PROJECT_DISABLE=1",
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
		"OPENCODE_DISABLE_CLAUDE_CODE=1",
		"OPENCODE_DISABLE_EXTERNAL_SKILLS=1",
		"OPENCODE_DISABLE_AUTOUPDATE=1",
		"OPENCODE_DISABLE_LSP_DOWNLOAD=1",
		"OPENCODE_DISABLE_FILEWATCHER=1",
		"OPENCODE_DISABLE_FFF=1",
		"OPENCODE_PRINT_LOGS=0",
		"OPENCODE_CONFIG_CONTENT="+config,
	)
	process.Env = withoutEnvSecretsEnvironment(process.Env)
	if policy.writing() {
		process.Env = append(process.Env, sandbox.GitEnvironment()...)
		process.Env = append(process.Env, sandbox.CacheEnvironment(base)...)
	}

	return process, nil
}

// secretStoreRules deny reading every secret store (sandbox.SecretStores)
// and open the worker's own directories in them again. The worktree's own
// Git directory normally lies in the shared one; it is named too, as for
// Claude Code, in case it does not.
func secretStoreRules(policy WorkerPolicy, runtimeDirectory string) (string, error) {
	return sandbox.WorkerSecretRules(sandbox.WorkerReads{
		StateDirectories: policy.StateDirectories,
		Readable: append([]string{policy.Checkout, runtimeDirectory, policy.CommonGitDir, policy.Git.GitDir},
			policy.ReadDirectories...),
		Keychains:   sandbox.DenyKeychains,
		ReadOnly:    !policy.writing(),
		DeniedFiles: []string{policy.EnvFile},
	})
}

func isWithin(directory, path string) bool {
	relative, err := filepath.Rel(directory, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

type restriction struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

func workerConfig(policy WorkerPolicy) (string, error) {
	config := make(map[string]json.RawMessage)
	if inherited := os.Getenv("OPENCODE_CONFIG_CONTENT"); inherited != "" {
		if err := json.Unmarshal([]byte(inherited), &config); err != nil || config == nil {
			return "", errors.New("provide valid JSON in OPENCODE_CONFIG_CONTENT so OpenCode can apply worker settings")
		}
	}

	data, err := json.Marshal(applyWorkerConfig(policy, config))
	return string(data), err
}

func applyWorkerConfig(policy WorkerPolicy, config map[string]json.RawMessage) map[string]json.RawMessage {
	// A writer's config is its only configuration document. A read-only
	// worker also reads the user's files, and OpenCode takes the whole
	// experimental block from the highest-priority document that has one, so
	// a block added here would hide the user's other experimental settings.
	// The environment turns env_secrets off for both (withoutEnvSecretsFlag).
	if policy.writing() || isJSONObject(config["experimental"]) {
		config["experimental"] = withoutEnvSecretsSetting(config["experimental"])
	}
	permissions := []restriction{{"*", "*", "deny"}}
	for _, action := range []string{"read", "glob", "grep"} {
		permissions = append(permissions, restriction{action, "*", "allow"})
	}
	// The question tool only asks the user, who answers in the TUI as an ACP
	// form. Without this rule OpenCode never offers the tool to the model.
	permissions = append(permissions, restriction{"question", "*", "allow"})
	policies := []restriction{
		{"plugin.use", "*", "deny"},
		{"mcp.use", "*", "deny"},
		{"skill.use", "*", "deny"},
		{"websearch.use", "*", "deny"},
	}
	// A policy denial cannot be overridden by a grant, so a worker that may
	// read an additional directory, a read directory or a dependency cache,
	// drops the blanket denial. The permission
	// rules above still deny external_directory for every directory that is
	// not the checkout or an additional directory, and the operating system
	// profile keeps a writer from writing an additional directory.
	if len(policy.additionalDirectories()) == 0 {
		policies = append(policies, restriction{"tool.use", "external_directory:*", "deny"})
	}

	agent := readOnlyAgent
	descriptor := worker.Descriptor{Role: worker.ReadOnly, Repository: policy.Checkout}
	if policy.writing() {
		agent = writingAgent
		descriptor = worker.Descriptor{
			Role: worker.Writing, Repository: policy.SourceCheckout, Branch: policy.Branch,
			MergeBase: policy.Git.MergeBase, CommitConvention: policy.CommitConvention,
			StartPolicy: worker.StartPolicy{AskApprovals: policy.AskApprovals, Commit: policy.Commit},
		}
		permissions = append(permissions, restriction{"edit", "*", "allow"}, restriction{"shell", "*", "ask"}, restriction{"webfetch", "*", "ask"})
		// OpenCode applies the last matching rule, so these denials win over
		// the ask rule above for every web fetch target and redirect hop.
		permissions = append(permissions, nonPublicWebFetchDenials()...)
		policies = append(policies,
			restriction{"tool.use", "execute:*", "deny"},
			restriction{"tool.use", "subagent:*", "deny"},
			// The charter delegates worktree removal to the coordinating
			// agent; keep OpenCode's own removal tool out of reach.
			restriction{"tool.use", "opencode_worktree_remove:*", "deny"},
		)
	} else if len(policy.DependencyCaches) != 0 {
		// The shell is offered only so that the worker can look into the
		// dependency caches: every command asks, and the session refuses
		// all but the cache reads (Session.readOnlyShell).
		permissions = append(permissions, restriction{"shell", "*", "ask"})
		policies = append(policies, restriction{"tool.use", "edit:*", "deny"})
	} else {
		policies = append(policies, restriction{"tool.use", "edit:*", "deny"}, restriction{"tool.use", "shell:*", "deny"})
	}

	if policy.hasShell() {
		// Better Orchestrator's shell tool, the one MCP server a worker
		// may use, returns its results as the tool calls' own results
		// (shell_tool.go). OpenCode applies the last matching policy.
		permissions = append(permissions, restriction{shellToolName, "*", "allow"})
		policies = append(policies, restriction{"mcp.use", shellToolServer, "allow"})
	}

	if len(policy.GitHubRead) > 0 {
		permissions = append(permissions, restriction{shellToolServer + "_github_read", "*", "allow"})
		if !policy.hasShell() {
			policies = append(policies, restriction{"mcp.use", shellToolServer, "allow"})
		}
	}
	descriptor.GitHubRead = policy.GitHubRead
	charter := descriptor.Charter(policy.Checkout)
	if !policy.writing() && len(policy.DependencyCaches) != 0 {
		charter += sandbox.ReadOnlyCacheCommandsInstructions
	}
	config["default_agent"], _ = json.Marshal(agent)
	config["agents"], _ = json.Marshal(object{agent: object{
		"mode": "primary", "system": charter, "permissions": permissions,
	}})
	config["policies"], _ = json.Marshal(policies)
	config["permissions"], _ = json.Marshal(permissions)
	delete(config, "permission")
	return config
}

// nonPublicWebFetchDenials keeps an approved web fetch away from local and
// private networks.
//
// OpenCode 2.4.1 asks only for the URL a webfetch call names. It then follows
// up to ten redirects on its own and checks each hop with assertNotDenied,
// which blocks a hop only when a deny rule matches its URL. Without these
// rules an approved public URL could redirect to a loopback service or the
// link-local metadata address and return that body to the model.
//
// OpenCode matches a resource with an anchored glob in which "*" spans any
// characters, including dots and slashes. Redirect hops are matched in their
// WHATWG-serialized form: lowercase host, IPv4 in dotted decimal (so 0x7f.1
// and 2130706433 become 127.0.0.1) and compressed IPv6 in brackets. Each
// pattern therefore pins the scheme and the start of the host.
//
// Limits: the rules see URLs, not resolved addresses, so a DNS name that
// resolves to a private address is still reachable. A DNS name that begins
// like a private IPv4 prefix ("10.example.com") or a public URL whose path
// contains ".localhost/" or ".local/" is denied as well. The URL a webfetch
// call names first is matched as written rather than normalized; the user
// sees and approves that exact URL.
func nonPublicWebFetchDenials() []restriction {
	hosts := []string{
		"0.*",                  // "this" network; 0.0.0.0 reaches local services
		"10.*",                 // private
		"127.*",                // loopback
		"169.254.*",            // link-local, including cloud metadata
		"192.0.0.*",            // IETF protocol assignments
		"192.168.*",            // private
		"198.18.*", "198.19.*", // benchmarking
	}
	for octet := 16; octet <= 31; octet++ {
		hosts = append(hosts, fmt.Sprintf("172.%d.*", octet)) // private
	}
	for octet := 64; octet <= 127; octet++ {
		hosts = append(hosts, fmt.Sprintf("100.%d.*", octet)) // carrier-grade NAT
	}
	for octet := 224; octet <= 255; octet++ {
		// 224/4 multicast, 240/4 reserved including 255.255.255.255
		hosts = append(hosts, fmt.Sprintf("%d.*", octet))
	}
	hosts = append(hosts,
		"[::*",         // unspecified, loopback, IPv4-mapped and IPv4-compatible
		"[64:ff9b:*",   // NAT64 translations of IPv4 addresses
		"[2002:*",      // 6to4 translations of IPv4 addresses
		"[fc*", "[fd*", // unique local
		"[fe*", // link-local and deprecated site-local
		"[ff*", // multicast
	)
	for _, name := range []string{"localhost", "*.localhost", "*.local"} {
		for _, end := range []string{"/*", ":*", "./*", ".:*"} {
			hosts = append(hosts, name+end)
		}
	}

	// OpenCode refuses schemes other than http and https. A shared "http*"
	// prefix would also match "://127." anywhere in a public URL's query.
	// A redirect hop keeps any userinfo in its normalized form, so
	// "http://name@127.0.0.1/" also needs a rule. The userinfo variant
	// over-denies a public URL that contains "@127." later on, which is
	// acceptable.
	denials := make([]restriction, 0, 4*len(hosts))
	for _, scheme := range []string{"http://", "https://"} {
		for _, host := range hosts {
			denials = append(denials,
				restriction{"webfetch", scheme + host, "deny"},
				restriction{"webfetch", scheme + "*@" + host, "deny"})
		}
	}

	return denials
}

// verifyVersion checks the OpenCode release and reports whether it calls
// the shell tool (callsShellTool).
func verifyVersion(ctx context.Context, process *exec.Cmd) (bool, error) {
	args := append([]string{}, process.Args[1:len(process.Args)-1]...)
	command := exec.CommandContext(ctx, process.Path, append(args, "--version")...)
	command.Dir, command.Env = process.Dir, process.Env

	output, err := command.Output()
	if err != nil {
		return false, errors.New("could not verify OpenCode in its worker sandbox; check the installation and macOS sandbox support")
	}

	return callsShellTool(string(output)), supportedVersion(string(output))
}

// supportedVersion accepts the OpenCode releases whose configuration policy,
// tool schemas and ACP messages the sandbox adapter was checked against:
// 2.4.1 and later 2.4 patches, and 2.5 (checked with 2.5.1).
func supportedVersion(output string) error {
	version := strings.TrimPrefix(strings.TrimSpace(output), "opencode v")
	if patch, found := strings.CutPrefix(version, "2.4."); found {
		if number, err := strconv.Atoi(patch); err == nil && number >= 1 {
			return nil
		}
	}
	if patch, found := strings.CutPrefix(version, "2.5."); found {
		if number, err := strconv.Atoi(patch); err == nil && number >= 0 {
			return nil
		}
	}

	return errors.New("incompatible OpenCode version; install OpenCode 2.4.1 or later, up to a 2.5 patch, to run an OpenCode worker")
}

// callsShellTool reports whether an OpenCode release returns the results of
// Better Orchestrator's shell tool as the calls' own results: checked with
// 2.5.1 (ADR 0012). OpenCode 2.4 keeps the follow-up prompt.
func callsShellTool(output string) bool {
	patch, found := strings.CutPrefix(strings.TrimPrefix(strings.TrimSpace(output), "opencode v"), "2.5.")
	number, err := strconv.Atoi(patch)
	return found && err == nil && number >= 0
}

// newSessionParams are the ACP parameters that open or resume a session on the
// worker's checkout. The additional directories are the only places outside
// the checkout OpenCode's tools may read. The operating system profile lets
// the process read everything but the secret stores (sandbox.SecretStores);
// what blocks the tools elsewhere is OpenCode's own
// external_directory check, which needs both this grant and the policy change
// in applyWorkerConfig.
func (p WorkerPolicy) newSessionParams() object {
	params := object{"cwd": p.Checkout, "mcpServers": []any{}}
	if directories := p.additionalDirectories(); len(directories) != 0 {
		params["additionalDirectories"] = directories
	}
	return params
}

// additionalDirectories are the directories outside the checkout OpenCode's
// tools may read: the read directories and the dependency caches.
func (p WorkerPolicy) additionalDirectories() []string {
	directories := slices.Clone(p.ReadDirectories)
	for _, cache := range p.DependencyCaches {
		if !slices.Contains(directories, cache) {
			directories = append(directories, cache)
		}
	}
	return directories
}

// OpenCode 2.5 stores secrets in plain text in its database and injects them
// into shell commands when the opt-in flag env_secrets is on. Workers never
// use it: the flag is set in OPENCODE_FLAGS or as experimental.env_secrets,
// and OPENCODE_FLAGS outranks every configuration document.
const envSecretsFlag = "env_secrets"

// withoutEnvSecretsSetting returns the experimental block with env_secrets
// turned off and every other setting unchanged.
func isJSONObject(raw json.RawMessage) bool {
	var object map[string]json.RawMessage

	return json.Unmarshal(raw, &object) == nil && object != nil
}

func withoutEnvSecretsSetting(experimental json.RawMessage) json.RawMessage {
	var settings map[string]json.RawMessage
	_ = json.Unmarshal(experimental, &settings)
	if settings == nil {
		settings = make(map[string]json.RawMessage)
	}

	settings[envSecretsFlag] = json.RawMessage("false")
	encoded, _ := json.Marshal(settings)
	return encoded
}

// withoutEnvSecretsFlag returns the comma-separated OPENCODE_FLAGS list
// without any env_secrets entry and with -env_secrets last, which turns the
// flag off whatever a configuration document says.
func withoutEnvSecretsFlag(inherited string) string {
	var flags []string
	for _, item := range strings.Split(inherited, ",") {
		item = strings.TrimSpace(item)
		if item != "" && strings.TrimPrefix(item, "-") != envSecretsFlag {
			flags = append(flags, item)
		}
	}

	return strings.Join(append(flags, "-"+envSecretsFlag), ",")
}

// withoutEnvSecretsEnvironment replaces the inherited OPENCODE_FLAGS with
// withoutEnvSecretsFlag's list and keeps the other flags.
func withoutEnvSecretsEnvironment(environment []string) []string {
	inherited := ""
	result := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if value, found := strings.CutPrefix(entry, "OPENCODE_FLAGS="); found {
			inherited = value
			continue
		}
		result = append(result, entry)
	}

	return append(result, "OPENCODE_FLAGS="+withoutEnvSecretsFlag(inherited))
}

// hostAccess is what the writer's commands in the host sandbox may use
// outside the worktree.
func (p WorkerPolicy) hostAccess() sandbox.HostAccess {
	return sandbox.HostAccess{
		CommonGitDir: p.CommonGitDir, ReadPaths: p.ReadDirectories, StateDirectories: p.StateDirectories,
		EnvFile: p.EnvFile, LocalhostPorts: p.LocalhostPorts,
	}
}
