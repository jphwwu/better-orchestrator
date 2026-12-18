package copilot

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// The policy is a pure function, so none of these paths exists.
const (
	stateRoot    = "/Users/me/.better-orchestrator"
	workerHome   = stateRoot + "/copilot-home/worker_a"
	ownWorktree  = stateRoot + "/worktrees/worker_a"
	sharedGit    = "/Users/me/code/app/.git"
	ownGitDir    = sharedGit + "/worktrees/worker_a"
	mavenCache   = "/Users/me/.m2/repository"
	diffSnapshot = stateRoot + "/diffs/worker_a"
)

func testInputs(role worker.Role) policyInputs {
	return policyInputs{
		role: role, home: workerHome, checkout: ownWorktree,
		files: privateFiles{
			temp: workerHome + "/commands/tmp", cache: workerHome + "/commands/cache", gitConfig: workerHome + "/commands/gitconfig",
		},
		gitMetadata: []string{sharedGit, ownGitDir, ownWorktree + "/.git"},
		readable:    []string{diffSnapshot, mavenCache},
		stores: []sandbox.SecretStore{
			{Path: "/Users/me/.ssh"}, {Path: "/Users/me/.netrc", File: true}, {Path: "/Users/me/Library/Keychains"},
			{Path: "/Users/me/.m2/settings.xml", File: true},
			{Path: stateRoot, State: true}, {Path: "/Users/me/other-state", State: true},
		},
	}
}

func testPolicy(t *testing.T, in policyInputs) sandboxSettings {
	t.Helper()
	policy, err := sandboxPolicy(in)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestSandboxPolicyOpensAWorkersOwnPathsPerRole(t *testing.T) {
	for role, writesCheckout := range map[worker.Role]bool{worker.Writing: true, worker.ReadOnly: false} {
		t.Run(string(role), func(t *testing.T) {
			files := testPolicy(t, testInputs(role)).UserPolicy.Filesystem
			if got := files.writable(ownWorktree + "/main.go"); got != writesCheckout {
				t.Errorf("checkout writable = %v, want %v", got, writesCheckout)
			}
			for _, path := range []string{workerHome + "/commands/tmp/x", workerHome + "/commands/cache/go-build"} {
				if !files.writable(path) {
					t.Errorf("the private %s is not writable", path)
				}
			}
			for _, path := range []string{
				ownWorktree + "/main.go", sharedGit + "/objects/pack", ownGitDir + "/HEAD", mavenCache + "/a.jar", diffSnapshot + "/diff.patch",
				workerHome + "/commands/gitconfig",
			} {
				if !files.readable(path) {
					t.Errorf("%s is not readable", path)
				}
			}
			for _, path := range []string{
				sharedGit + "/config", sharedGit + "/refs/heads/main", ownGitDir + "/index", ownWorktree + "/.git", mavenCache + "/a.jar",
				diffSnapshot + "/diff.patch", workerHome + "/commands/gitconfig",
				// Neither may be swapped for a link.
				workerHome + "/commands", workerHome + "/" + settingsFile,
			} {
				if files.writable(path) {
					t.Errorf("%s is writable", path)
				}
			}
		})
	}
}

func TestSandboxPolicyKeepsSecretsAndOtherWorkersClosed(t *testing.T) {
	for _, role := range []worker.Role{worker.Writing, worker.ReadOnly} {
		t.Run(string(role), func(t *testing.T) {
			files := testPolicy(t, testInputs(role)).UserPolicy.Filesystem
			for _, path := range []string{"/Users/me/.ssh", "/Users/me/.netrc", "/Users/me/Library/Keychains", "/Users/me/.m2/settings.xml", "/Users/me/other-state"} {
				if !slices.Contains(files.DeniedPaths, path) {
					t.Errorf("%s is not denied", path)
				}
			}
			for _, path := range []string{
				stateRoot, stateRoot + "/worktrees/worker_b/main.go", stateRoot + "/copilot-home/worker_b/" + settingsFile,
				stateRoot + "/runtime-records/worker_b", stateRoot + "/workers.json", stateRoot + "/service.sock", stateRoot + "/service.log",
				workerHome + "/" + settingsFile, workerHome + "/session-state/s/events.jsonl", workerHome + "/copilot-process.pid",
				"/Users/me/.gitconfig", "/Users/me/code/app/main.go",
			} {
				if files.readable(path) || files.writable(path) {
					t.Errorf("%s is open", path)
				}
			}
		})
	}
}

func TestSandboxPolicyWritesEverySwitchOutAndGrantsNoURL(t *testing.T) {
	for _, role := range []worker.Role{worker.Writing, worker.ReadOnly} {
		data, err := json.Marshal(testPolicy(t, testInputs(role)))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		_ = json.Unmarshal(data, &got)
		user := got["userPolicy"].(map[string]any)
		delete(user, "filesystem")
		want := `{"addCurrentWorkingDirectory":false,"allowBypass":false,"allowDevToolAccess":false,"auth":{"gh":false,"git":false},` +
			`"enabled":true,"sandboxExtensions":true,"sandboxLspServers":true,"sandboxMcpServers":false,` +
			`"userPolicy":{"network":{"allowLocalNetwork":false,"allowOutbound":false},"seatbelt":{"keychainAccess":false}}}`
		if data, _ := json.Marshal(got); string(data) != want {
			t.Errorf("%s: policy without its paths =\n%s\nwant\n%s", role, data, want)
		}
	}
}

func TestReadPathAddsItselfToTheSandboxPolicyAndNothingElse(t *testing.T) {
	for _, role := range []worker.Role{worker.Writing, worker.ReadOnly} {
		in := testInputs(role)
		before := testPolicy(t, in)
		in.readable = append(in.readable, "/Users/me/specs")
		after := testPolicy(t, in)

		if !slices.Contains(after.UserPolicy.Filesystem.ReadonlyPaths, "/Users/me/specs") {
			t.Fatalf("%s: the read path is missing: %v", role, after.UserPolicy.Filesystem)
		}
		after.UserPolicy.Filesystem.ReadonlyPaths = slices.DeleteFunc(after.UserPolicy.Filesystem.ReadonlyPaths, func(path string) bool { return path == "/Users/me/specs" })
		left, _ := json.Marshal(before)
		right, _ := json.Marshal(after)
		if string(left) != string(right) {
			t.Errorf("%s: the read path changed more than itself:\n%s\n%s", role, left, right)
		}
	}
}

// The bundled skills of the running release are opened, not those of the
// pin: after an update the pin's directory may be gone.
func TestSystemReadsOpenTheSkillsOfTheRunningRelease(t *testing.T) {
	newFixture(t)
	reads, err := systemReads("1.0.128")
	if err != nil {
		t.Fatal(err)
	}
	want, err := bundledSkills("1.0.128")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(want, "/1.0.128/builtin") || !slices.Contains(reads, want) {
		t.Errorf("system reads %v miss the skills %s of 1.0.128", reads, want)
	}
	pinned, _ := bundledSkills(Pin)
	if slices.Contains(reads, pinned) {
		t.Errorf("system reads open the pin's skills %s for 1.0.128", pinned)
	}
}

// Copilot opens some system directories for reading by itself, and a state
// directory that holds the worker's own directories cannot be denied.
func TestSandboxPolicyRefusesAStateDirectoryThatCopilotOpensByItself(t *testing.T) {
	newFixture(t)
	reads, err := systemReads(Pin)
	if err != nil {
		t.Fatal(err)
	}
	skills, err := bundledSkills(Pin)
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"/usr/local/var/bo", "/opt/homebrew/var/bo", "/opt/homebrew", "/USR/Local/bo", skills + "/bo", "/Library/bo", "/private/etc/bo", "/usr/share/bo"} {
		in := testInputs(worker.ReadOnly)
		in.systemReads, in.home, in.checkout = reads, root+"/copilot-home/worker_a", root+"/worktrees/worker_a"
		in.files = privateFiles{temp: in.home + "/commands/tmp", cache: in.home + "/commands/cache", gitConfig: in.home + "/commands/gitconfig"}
		in.gitMetadata, in.readable, in.stores = nil, nil, []sandbox.SecretStore{{Path: root, State: true}}
		if _, err := sandboxPolicy(in); err == nil || !strings.Contains(err.Error(), "state directory "+root+":") {
			t.Errorf("state directory %s: %v, want a refusal that names it", root, err)
		}
	}

	// One beside them, or another service's that the policy denies, is fine.
	in := testInputs(worker.ReadOnly)
	in.systemReads, in.stores = reads, append(in.stores, sandbox.SecretStore{Path: "/usr/local/var/other", State: true})
	if files := testPolicy(t, in).UserPolicy.Filesystem; !slices.Contains(files.DeniedPaths, "/usr/local/var/other") {
		t.Errorf("the other state directory is not denied: %v", files.DeniedPaths)
	}
}

func TestSandboxPolicyRefusesInputsThatWouldOpenTooMuchOrCannotBeExpressed(t *testing.T) {
	tests := map[string]struct {
		change func(*policyInputs)
		want   string
	}{
		"relative checkout":     {func(in *policyInputs) { in.checkout = "app" }, "not absolute"},
		"empty private":         {func(in *policyInputs) { in.files.temp = "" }, "empty path"},
		"variable":              {func(in *policyInputs) { in.checkout = "/Users/me/$HOME" }, "cannot express"},
		"glob in a store":       {func(in *policyInputs) { in.stores[0].Path = "/Users/me/*" }, "cannot express"},
		"not clean":             {func(in *policyInputs) { in.readable[0] = "/Users/me/specs/../.ssh" }, "cannot name"},
		"root":                  {func(in *policyInputs) { in.readable[0] = "/" }, "cannot name"},
		"the policy itself":     {func(in *policyInputs) { in.stores, in.readable[0] = nil, workerHome }, "with the policy itself"},
		"state directory":       {func(in *policyInputs) { in.readable[0] = "/Users/me/other-state" }, "state directory"},
		"above the state":       {func(in *policyInputs) { in.home, in.readable[0] = "/elsewhere", "/Users/me" }, "state directory"},
		"inside a secret store": {func(in *policyInputs) { in.readable[0] = "/Users/me/.ssh/keys" }, "secret store"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			in := testInputs(worker.ReadOnly)
			test.change(&in)
			if policy, err := sandboxPolicy(in); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("policy = %+v, %v; want a refusal with %q", policy, err, test.want)
			}
		})
	}
}
