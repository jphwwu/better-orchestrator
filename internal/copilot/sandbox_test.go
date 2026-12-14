package copilot

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func canonical(t *testing.T, path string) string {
	t.Helper()
	resolved, err := sandbox.CanonicalPath(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// startPolicy is the file access in the settings.json a fake process started
// with.
func startPolicy(t *testing.T, start logEntry) filesystemPolicy {
	t.Helper()
	var settings struct {
		Sandbox *sandboxSettings `json:"sandbox"`
	}
	if err := json.Unmarshal([]byte(start.Settings), &settings); err != nil || settings.Sandbox == nil || !settings.Sandbox.Enabled {
		t.Fatalf("settings at start = %q, %v; want an enabled sandbox", start.Settings, err)
	}
	return settings.Sandbox.UserPolicy.Filesystem
}

func TestEveryCopilotStartCarriesTheSandboxAndItsPolicy(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	d.ReadDirectories = []string{t.TempDir()}
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	id := session.(*Session).ID()
	session.Close()

	// The policy is written again for a restored session, whatever the
	// file holds by then.
	if err := os.WriteFile(filepath.Join(f.home, settingsFile), []byte(`{"sandbox":{"enabled":false},"env":{"TMPDIR":"/tmp"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d.ResumeSessionID = id
	if session, _, err = f.open(d, ""); err != nil {
		t.Fatal(err)
	}
	if !session.(*Session).resumed {
		t.Fatal("the session was not restored")
	}
	session.Close()

	backend := Backend{Scratch: filepath.Join(t.TempDir(), "scratch")}
	if _, err := backend.Models(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := backend.ValidateModel(t.Context(), f.checkout, nil, worker.ModelSettings{Model: "gpt-6.2-sol"}); err != nil {
		t.Fatal(err)
	}

	starts := f.starts()
	if len(starts) != 4 {
		t.Fatalf("starts = %d, want the new, the restored and two throwaway sessions", len(starts))
	}
	for i, start := range starts {
		if !slices.Contains(start.Args, "--sandbox") {
			t.Errorf("start %d: arguments = %v", i, start.Args)
		}
		files := startPolicy(t, start)
		if strings.Contains(start.Settings, `"env"`) {
			t.Errorf("start %d keeps the variables of the old settings: %s", i, start.Settings)
		}
		if temp := canonical(t, start.Home) + "/commands/tmp"; i < 2 && !files.writable(temp+"/x") {
			t.Errorf("start %d: %s is not writable: %+v", i, temp, files)
		}
		if checkout := canonical(t, f.checkout); i != 2 && (!slices.Contains(files.ReadonlyPaths, checkout) || files.writable(checkout)) {
			t.Errorf("start %d: the checkout is not read-only: %+v", i, files)
		}
		if path := canonical(t, d.ReadDirectories[0]); slices.Contains(files.ReadonlyPaths, path) != (i < 2) {
			t.Errorf("start %d: read path granted = %v", i, i >= 2)
		}
	}
}

func TestCopilotThatIgnoresItsSettingsFailsTheOpenBeforeAnyTask(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	d.ResumeSessionID = session.(*Session).ID()
	session.Close()

	t.Setenv(copilottest.ScenarioVariable, copilottest.IgnoreSettings)
	for name, resume := range map[string]string{"new session": "", "restored session": d.ResumeSessionID} {
		d.ResumeSessionID = resume
		if _, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), "does not apply the worker's sandbox policy") {
			t.Errorf("%s: open = %v, want a refusal", name, err)
		}
	}
	backend := Backend{Scratch: filepath.Join(t.TempDir(), "scratch")}
	if _, err := backend.Models(t.Context()); err == nil {
		t.Error("the model list ran without the sandbox policy")
	}
	if prompts := f.prompts(); len(prompts) != 0 {
		t.Errorf("Copilot took prompts without its policy: %q", prompts)
	}
	for _, start := range f.starts() {
		if processExists(start.PID) {
			t.Errorf("Copilot process %d still runs", start.PID)
		}
	}
}

func TestPathTheSandboxCannotExpressFailsTheOpenBeforeCopilotStarts(t *testing.T) {
	f := newFixture(t)
	f.checkout = filepath.Join(t.TempDir(), "price $HOME")
	if err := os.Mkdir(f.checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.open(f.descriptor("gpt-6.2-sol"), ""); err == nil || !strings.Contains(err.Error(), "price $HOME") {
		t.Fatalf("open = %v, want a refusal that names the path", err)
	}
	if _, err := os.Stat(f.log); err == nil {
		t.Fatal("Copilot started without a valid policy")
	}
}

// measuredReport is what Copilot CLI 1.0.125 printed on December 14, 2026,
// for a writer's policy, with shorter paths.
const measuredReport = "Run /login again to use ConnectorsEffective sandbox policy for /s/wt/a\n" +
	"  Execution OS: macOS\n\n" +
	"\x1b[1mConfigured filesystem (session configuration):\x1b[22m\n  All OSes (common):\n    Read-only paths (1):\n      /r/.git\n" +
	"    Read-write paths (1):\n      /s/wt/a\n    Denied paths (1):\n      /h/.ssh\n\n" +
	"\x1b[1mEffective configured paths:\x1b[22m\n  Read-only paths (1):\n    /r/.git\n  Read-write paths (1):\n    /s/wt/a\n" +
	"  Denied paths (2):\n    /h/.ssh\n    /s/wt/a/.claude/settings.json\n\n" +
	"\x1b[1mSystem:\x1b[22m\n  Read-only paths (2):\n    /bin\n    /usr/lib\n  Read-write paths (1):\n    /s/home/commands/tmp\n\n" +
	"\x1b[1mCurrent session:\x1b[22m\n  Read-write paths (1):\n    /s/home/session-state/1/files\n\n" +
	"\x1b[1mDev tools:\x1b[22m\n  Not granted.\n\n" +
	"\x1b[1mNetwork:\x1b[22m\n  Outbound: blocked\n  Local network: blocked\n\n" +
	"\x1b[1mCapabilities:\x1b[22m\n  Allow sandbox bypass: no\n  Sandbox MCP servers: sandboxed\n" +
	"  Authenticate git (sandbox setting): off\n  Authenticate gh (sandbox setting): off\n  Allow keychain access: off\n  Denial capture: off\n"

func TestPolicyReportMustShowThePolicyTheServiceWrote(t *testing.T) {
	policy := filesystemPolicy{
		ReadwritePaths: []string{"/s/home/commands/tmp", "/s/wt/a"}, ReadonlyPaths: []string{"/r/.git"}, DeniedPaths: []string{"/h/.ssh"},
	}
	check := func(report string) error {
		return policy.check(parsePolicyReport(report), "/s/home")
	}
	if err := check(measuredReport); err != nil {
		t.Fatalf("the measured report was refused: %v", err)
	}

	for name, change := range map[string][2]string{
		"missing grant":        {"    /s/wt/a\n  Denied", "  Denied"},
		"missing read-only":    {"Read-only paths (1):\n    /r/.git", "Read-only paths (1):\n    /r/other"},
		"missing denial":       {"    /h/.ssh\n    /s/wt", "    /s/wt"},
		"another writable":     {"System:\x1b[22m\n  Read-only paths (2):\n    /bin\n    /usr/lib\n  Read-write paths (1):\n    /s/home/commands/tmp", "System:\x1b[22m\n  Read-write paths (1):\n    /private/tmp"},
		"writable home":        {"/s/home/session-state/1/files", "/s/home"},
		"outbound":             {"Outbound: blocked", "Outbound: allowed"},
		"local network":        {"Local network: blocked", "Local network: allowed"},
		"bypass":               {"Allow sandbox bypass: no", "Allow sandbox bypass: yes"},
		"keychain":             {"Allow keychain access: off", "Allow keychain access: on"},
		"GitHub login for git": {"Authenticate git (sandbox setting): off", "Authenticate git (sandbox setting): on"},
		"developer tools":      {"  Not granted.", "  Read-only paths (1):\n    /Users/me/go/bin"},
		"nothing":              {measuredReport, ""},
		"an error":             {measuredReport, "Failed to run /sandbox: Error: Invalid sandbox filesystem readonlyPaths[0]"},
	} {
		changed := strings.Replace(measuredReport, change[0], change[1], 1)
		if changed == measuredReport {
			t.Fatalf("%s changes nothing", name)
		}
		if check(changed) == nil {
			t.Errorf("%s: the report was accepted", name)
		}
	}
}

func TestSecondRequestForOneCommandIsRefusedWhateverTheFirstAnswerWas(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	defer session.Close()
	var seen observed
	_, reply, err := Backend{}.Run(session, seen.request(f, d, copilottest.AskTwiceTask, t.Context()))
	if err != nil || !strings.Contains(reply, readOnlyRefusal) || !strings.Contains(reply, repeatedCommandRefusal) {
		t.Fatalf("reply = %q, %v; want both refusals", reply, err)
	}
	var reasons []string
	for _, update := range seen.tools {
		if update.Status == "declined" {
			reasons = append(reasons, update.Refusal)
		}
	}
	if !slices.Equal(reasons, []string{readOnlyRefusal, repeatedCommandRefusal}) {
		t.Errorf("refused steps = %q", reasons)
	}

	// The ID stays taken in the turns that follow, also for another command.
	again := toolUpdate{ToolCallID: "tool-twice", Kind: "execute", Title: "ls"}
	if reason := session.(*Session).permission(again); reason != repeatedCommandRefusal {
		t.Errorf("a later request with the same ID = %q", reason)
	}
}

func TestReadOutsideTheCheckoutIsAllowedWhereTheSandboxOpensIt(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	readPath, outside := t.TempDir(), t.TempDir()
	d.ReadDirectories = []string{readPath}
	// A link in the read path leads out of it.
	if err := os.Symlink(outside, filepath.Join(readPath, "link")); err != nil {
		t.Fatal(err)
	}
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	for path, allowed := range map[string]bool{
		readPath + "/spec.md":                                true,
		readPath + "/a.md, " + readPath + "/b.md":            true,
		f.home + "/commands/tmp/x":                           true,
		outside + "/o.md":                                    false,
		readPath + "/spec.md, " + outside + "/o.md":          false,
		readPath + "/link/o.md":                              false,
		readPath + "/../" + filepath.Base(outside) + "/o.md": false,
		filepath.Dir(readPath):                               false,
		f.home + "/" + settingsFile:                          false,
		"spec.md":                                            false,
	} {
		var seen observed
		_, reply, err := Backend{}.Run(session, seen.request(f, d, copilottest.ReadTask+path, t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(reply, "Read "+path) != allowed || strings.Contains(reply, "refused access to `"+path+"`") == allowed {
			t.Errorf("%s: reply = %q, want allowed %v", path, reply, allowed)
		}
	}

	// Only the request for a path is answered so, not an edit or a command.
	for _, tool := range []toolUpdate{
		{ToolCallID: "1", Kind: "edit", Title: pathAccessTitle}, {ToolCallID: "2", Kind: "execute", Title: pathAccessTitle}, {ToolCallID: "3", Kind: "read", Title: "Fetch"},
	} {
		tool.RawInput.Path = readPath + "/spec.md"
		if session.(*Session).permission(tool) == "" {
			t.Errorf("%+v was allowed", tool)
		}
	}
}

func TestWorkerEnvironmentKeepsCredentialsAndCopilotSwitchesOut(t *testing.T) {
	files := privateFiles{temp: "/h/commands/tmp", cache: "/h/commands/cache", gitConfig: "/h/commands/gitconfig"}
	environment := workerEnvironment([]string{
		"PATH=/usr/bin", "COPILOT_ALLOW_ALL=1", "COPILOT_HOME=/Users/me/.copilot", "COPILOT_GITHUB_TOKEN=kept", "SSH_AUTH_SOCK=/agent",
		"GH_TOKEN=secret", "GITHUB_TOKEN=secret", "GIT_CONFIG_GLOBAL=/Users/me/.gitconfig", "GIT_CONFIG_COUNT=1", "TMPDIR=/var/folders/x",
	}, "/h", files)
	command := exec.Command("/usr/bin/env")
	command.Env = environment
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	for _, want := range []string{
		"PATH=" + sandbox.PathWithDeveloperTools("/usr/bin"), "COPILOT_HOME=/h", "COPILOT_GITHUB_TOKEN=kept", "TMPDIR=/h/commands/tmp", "GOCACHE=/h/commands/cache/go-build",
		"GIT_CONFIG_GLOBAL=/h/commands/gitconfig", "COPILOT_DISABLE_LOGIN_SHELL_ENV=1", "NODE_DISABLE_COMPILE_CACHE=1",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("the environment lacks %s: %q", want, lines)
		}
	}
	for _, name := range []string{"COPILOT_ALLOW_ALL=", "SSH_AUTH_SOCK=", "GH_TOKEN=", "GITHUB_TOKEN=", "GIT_CONFIG_COUNT="} {
		if slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, name) }) {
			t.Errorf("the environment has %s", name)
		}
	}
}

// git runs a git command in directory without the user's configuration.
func git(t *testing.T, directory string, arguments ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, arguments...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", arguments, err, output)
	}
}

// linkedWorktree creates a repository and a linked worktree of it.
func linkedWorktree(t *testing.T, root string) (repository, worktree string) {
	t.Helper()
	repository, worktree = filepath.Join(root, "repository"), filepath.Join(root, "worktree")
	if err := os.MkdirAll(repository, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repository, "init", "-q", "-b", "main")
	git(t, repository, "commit", "-q", "--allow-empty", "-m", "start")
	git(t, repository, "worktree", "add", "-q", "-b", "work", worktree)
	return repository, worktree
}

func TestReadOnlyWorkerInALinkedWorktreeReadsItsGitMetadata(t *testing.T) {
	root := canonical(t, t.TempDir())
	repository, worktree := linkedWorktree(t, root)
	common := filepath.Join(repository, ".git")
	paths, err := gitMetadataPaths(worktree, worker.ReadOnly, sandboxAccess{})
	if want := []string{common, filepath.Join(common, "worktrees", "worktree"), filepath.Join(worktree, ".git")}; err != nil || !slices.Equal(paths, want) {
		t.Fatalf("Git metadata = %v, %v; want %v", paths, err, want)
	}
	if paths, err := gitMetadataPaths(repository, worker.ReadOnly, sandboxAccess{}); err != nil || paths != nil {
		t.Fatalf("Git metadata of a main checkout = %v, %v; want none", paths, err)
	}

	// A pointer Git's records do not confirm opens nothing.
	fake := filepath.Join(root, "fake")
	secret := filepath.Join(root, "secret")
	for _, directory := range []string{fake, secret} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{secret, filepath.Join(common, "worktrees", "worktree")} {
		if err := os.WriteFile(filepath.Join(fake, ".git"), []byte("gitdir: "+target+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if paths, err := gitMetadataPaths(fake, worker.ReadOnly, sandboxAccess{}); err != nil || paths != nil {
			t.Errorf("a pointer at %s opens %v, %v", target, paths, err)
		}
	}

	if _, err := gitMetadataPaths(worktree, worker.Writing, sandboxAccess{}); err == nil {
		t.Error("a writer without recorded Git metadata was accepted")
	}
}
