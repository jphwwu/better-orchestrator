package copilot

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotStdioGetsAPrivateWorkingDirectoryForRelativeArguments(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	writeConfigFixture(t, source, mcpConfigFile, `{"mcpServers":{"package-server":{
		"type":"stdio","command":"npx","args":["-y","some-package","-rrelative.js","--mode=stdio"],
		"env":{"PATH":"bin:/usr/bin","NODE_OPTIONS":"--require relative.js","PYTHONPATH":"lib:."}
	}}}`)
	writeConfigFixture(t, f.home, "service-file", "keep")
	access := worker.StartAccess{MCPServers: []string{"package-server"}}
	imported, err := prepareFixtureConfiguration(source, f, access)
	if err != nil {
		t.Fatal(err)
	}
	data := readConfigFixture(t, f.home, mcpConfigFile)
	var installed struct{ MCPServers map[string]userMCPServer }
	if err := json.Unmarshal([]byte(data), &installed); err != nil {
		t.Fatal(err)
	}
	server := installed.MCPServers["package-server"]
	if server.Command != "npx" || strings.Join(server.Args, " ") != "-y some-package -rrelative.js --mode=stdio" ||
		server.Env["NODE_OPTIONS"] != "--require relative.js" || !filepath.IsAbs(server.Cwd) || !containsPath(f.home, server.Cwd) {
		t.Fatalf("stdio configuration = %+v", server)
	}
	entries, err := os.ReadDir(server.Cwd)
	if err != nil || len(entries) != 0 {
		t.Fatalf("private working directory entries = %v, %v", entries, err)
	}
	inputs := testInputs(worker.Writing)
	inputs.privateMCP = imported.protectPaths(f.home)
	policy := testPolicy(t, inputs).UserPolicy.Filesystem
	if policy.readable(server.Cwd) || policy.writable(server.Cwd) {
		t.Fatal("worker commands can access the private working directory")
	}
}

func TestCopilotStdioRefusesPathsInTheWorkerWritableDirectories(t *testing.T) {
	f := newFixture(t)
	temp := t.TempDir()
	path := filepath.Join(temp, "module.js")
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(temp, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(temp, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	hop := filepath.Join(t.TempDir(), "hop")
	if err := os.Symlink(filepath.Join(temp, "nested"), hop); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, server := range map[string]userMCPServer{
		"attached with equals": {Command: "/bin/echo", Args: []string{"-I" + path + "=suffix"}},
		"link before parent":   {Command: "/bin/echo", Args: []string{hop + "/../module.js"}},
		"attached flag":        {Command: "/bin/echo", Args: []string{"-r" + path}},
		"argument option":      {Command: "/bin/echo", Args: []string{"--path=" + path}},
		"symbolic link":        {Command: "/bin/echo", Args: []string{filepath.Join(link, "module.js")}},
		"path list":            {Command: "/bin/echo", Env: map[string]string{"PATH": "bin:" + temp + ":/bin"}},
		"environment options":  {Command: "/bin/echo", Env: map[string]string{"NODE_OPTIONS": "--require " + path}},
		"checkout cwd":         {Command: "/bin/echo", Cwd: f.checkout},
	} {
		t.Run(name, func(t *testing.T) {
			if err := server.checkCommand(f.checkout, temp); err == nil || !strings.Contains(err.Error(), "worker-writable") {
				t.Fatalf("writable directory refusal = %v", err)
			}
		})
	}
}

func TestCopilotUserImportSkipsUnusableServersAndReportsWhy(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	writeConfigFixture(t, f.home, "service-file", "keep")
	writeConfigFixture(t, source, mcpConfigFile, `{"mcpServers":{
		"shell":{"type":"local","command":"/bin/echo"},
		"invalid":{"type":"unknown"},
		"allowed":{"type":"local","command":"/bin/echo"},
		"login":{"type":"http","url":"https://example.invalid"}
	}}`)
	imported, err := prepareFixtureConfiguration(source, f, worker.StartAccess{CopilotConfig: "user"})
	if err != nil {
		t.Fatal(err)
	}
	assertConfigServers(t, f.home, "allowed")
	s := Session{imported: imported}
	statuses := s.MCPServerStatuses()
	// The usable server has not reported yet.
	if len(statuses) != 4 || statuses[0].Name != "allowed" || statuses[0].State != "pending" ||
		statuses[1].Name != "invalid" || !strings.Contains(statuses[1].Detail, "transport") ||
		statuses[2].Name != "login" || statuses[2].State != "needs-auth" || statuses[3].Name != "shell" ||
		!strings.Contains(statuses[3].Detail, "reserved") {
		t.Fatalf("skipped server status = %+v", statuses)
	}
	for _, name := range []string{"shell", "invalid", "login"} {
		if err := (Backend{UserConfiguration: source}).ValidateConfiguration(worker.StartAccess{MCPServers: []string{name}}, f.checkout); err == nil {
			t.Errorf("explicit selection of %s did not refuse admission", name)
		}
	}
}

func TestCopilotConfigurationRetriesAnImportWithoutAReceipt(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	writeConfigFixture(t, f.home, "settings.json", "service settings")
	writeConfigFixture(t, f.home, mcpConfigFile, "stale server")
	writeConfigFixture(t, f.home, "skills/old/SKILL.md", "stale skill")
	writeConfigFixture(t, f.home, "instructions/stale.md", "stale instructions")
	if _, err := prepareFixtureConfiguration(source, f, worker.StartAccess{MCPServers: []string{"alpha"}, Skills: []string{"one"}}); err != nil {
		t.Fatal(err)
	}
	assertConfigServers(t, f.home, "alpha")
	for _, path := range []string{"skills/old", "instructions"} {
		if _, err := os.Stat(filepath.Join(f.home, path)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("stale import %q remains: %v", path, err)
		}
	}
	if readConfigFixture(t, f.home, "settings.json") != "service settings" {
		t.Fatal("recovery altered service settings")
	}
}

// What lies in the home decides nothing: only an import opens the skills and
// closes the paths that can hold credentials, also when the session opens again.
func TestCopilotHomeEntriesCountOnlyAfterAnImport(t *testing.T) {
	for name, test := range map[string]struct {
		access          worker.StartAccess
		servers, skills bool
	}{
		"nothing": {},
		"servers": {access: worker.StartAccess{MCPServers: []string{"alpha"}}, servers: true},
		"skills":  {access: worker.StartAccess{Skills: []string{"one"}}, skills: true},
		"both":    {access: worker.StartAccess{MCPServers: []string{"alpha"}, Skills: []string{"one"}}, servers: true, skills: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			source := userConfigFixture(t)
			writeConfigFixture(t, f.home, mcpConfigFile, `{"mcpServers":{}}`)
			writeConfigFixture(t, f.home, "skills/old/SKILL.md", "stale skill")
			if !importsConfiguration(test.access) {
				source = ""
			}
			for _, open := range []string{"first open", "next open"} {
				imported, err := prepareFixtureConfiguration(source, f, test.access)
				if err != nil {
					t.Fatalf("%s: %v", open, err)
				}
				if got := len(imported.protectPaths(f.home)) != 0; got != test.servers {
					t.Errorf("%s: credentials protected = %v, want %v", open, got, test.servers)
				}
				if imported.SkillFiles != test.skills {
					t.Errorf("%s: skills imported = %v, want %v", open, imported.SkillFiles, test.skills)
				}
			}
		})
	}
}

func TestCopilotUserModeAcceptsAnExplicitlyClearedProfileSelection(t *testing.T) {
	if err := CheckConfigurationOptions(worker.StartAccess{CopilotConfig: "user", MCPServers: []string{}, Skills: []string{}}); err != nil {
		t.Fatal(err)
	}
}

func TestCopilotAdmissionNamesInvalidImportFiles(t *testing.T) {
	for name, makeFile := range map[string]func(string) error{
		"large.md": func(path string) error {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				return err
			}
			return os.Truncate(path, 65<<20)
		},
		"hard-link.md": func(path string) error {
			target := filepath.Join(filepath.Dir(path), "SKILL.md")
			return os.Link(target, path)
		},
		"pipe.md": func(path string) error { return syscall.Mkfifo(path, 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			source := userConfigFixture(t)
			if err := makeFile(filepath.Join(source, "skills", "one", name)); err != nil {
				t.Fatal(err)
			}
			err := (Backend{UserConfiguration: source}).ValidateConfiguration(worker.StartAccess{Skills: []string{"one"}}, f.checkout)
			if err == nil || (!strings.Contains(err.Error(), name) && !(name == "hard-link.md" && strings.Contains(err.Error(), "SKILL.md"))) {
				t.Fatalf("invalid file refusal = %v", err)
			}
		})
	}
}

func TestCopilotCredentialMaskingKeepsOrdinaryAndShortValues(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	writeConfigFixture(t, f.home, "service-file", "keep")
	writeConfigFixture(t, source, mcpConfigFile, `{"mcpServers":{"local":{"type":"stdio","command":"/bin/echo",
		"env":{"DEBUG":"1","NODE_ENV":"integration","SHORT_KEY":"abc1234","API_TOKEN":"fixture\ncredential"}}}}`)
	m, err := prepareFixtureConfiguration(source, f, worker.StartAccess{MCPServers: []string{"local"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "1 integration abc1234 [redacted] [redacted]"
	if got := m.redact("1 integration abc1234 fixture\\ncredential fixture\ncredential"); got != want {
		t.Fatalf("masked output = %q, want %q", got, want)
	}
}

func TestCopilotInstalledToolRunsOnlyWithTheServerAllowance(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	writeConfigFixture(t, f.home, "service-file", "keep")
	imported, err := prepareFixtureConfiguration(source, f, worker.StartAccess{MCPServers: []string{"alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []worker.Role{worker.Writing, worker.ReadOnly} {
		t.Run(string(role), func(t *testing.T) {
			withAllow := arguments(role, imported)
			for _, rule := range []struct {
				flag   string
				allows bool
			}{{"", false}, {"alpha", true}, {"alpha(fixture)", true}, {"alpha(other-tool)", false}} {
				args := slices.DeleteFunc(slices.Clone(withAllow), func(arg string) bool { return arg == "--allow-tool=alpha" })
				if rule.flag != "" {
					args = append(args, "--allow-tool="+rule.flag)
				}
				process := exec.CommandContext(t.Context(), os.Getenv("BETTER_ORCHESTRATOR_COPILOT"), args...)
				process.Env = append(os.Environ(), "COPILOT_HOME="+f.home)
				process.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":91,"method":"session/new","params":{"mcpServers":[]}}
{"jsonrpc":"2.0","id":92,"method":"session/prompt","params":{"prompt":[{"type":"text","text":"` + copilottest.ImportedMCPToolTask + `alpha"}]}}
{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"refused fixture operation"}}
`)
				output, err := process.CombinedOutput()
				if err != nil {
					t.Fatalf("fake CLI: %v: %s", err, output)
				}
				var permissionRequests int
				var sessionOpened, connectedAfterOpen bool
				for line := range strings.Lines(string(output)) {
					var event message
					if json.Unmarshal([]byte(line), &event) != nil {
						continue
					}
					if string(event.ID) == "91" {
						sessionOpened = true
					}
					if sessionOpened && event.Method == sessionEventMethod &&
						strings.Contains(string(event.Params), `"serverName":"alpha"`) && strings.Contains(string(event.Params), `"status":"connected"`) {
						connectedAfterOpen = true
					}
					if event.Method == "session/request_permission" {
						permissionRequests++
						checkImportedMCPPermission(t, role, event.Params)
					}
				}
				if !connectedAfterOpen {
					t.Error("the fake did not report the imported server connected after opening the session")
				}
				wantPermissions := 1
				if rule.allows {
					wantPermissions = 0
				}
				if permissionRequests != wantPermissions {
					t.Errorf("rule %q sent %d permission requests, want %d", rule.flag, permissionRequests, wantPermissions)
				}
				if ran := strings.Contains(string(output), "Imported MCP tool ran"); ran != rule.allows {
					t.Errorf("tool ran = %v with rule %q, want %v", ran, rule.flag, rule.allows)
				}
			}
		})
	}
}

func checkImportedMCPPermission(t *testing.T, role worker.Role, params json.RawMessage) {
	t.Helper()
	var request struct {
		SessionID string
		ToolCall  struct {
			Kind     string
			Title    string
			RawInput map[string]string
		}
	}
	if err := json.Unmarshal(params, &request); err != nil || request.ToolCall.Kind != "other" ||
		request.ToolCall.Title != "fixture" || request.ToolCall.RawInput["query"] != "fixture" ||
		strings.Contains(string(params), "serverName") || strings.Contains(string(params), "alpha") {
		t.Errorf("unrecognized imported tool permission request: %s", params)
	}
	session := Session{sessionID: request.SessionID, role: role}
	if _, reason := session.decidePermission(params); reason == "" {
		t.Error("the permission table allowed an unidentified MCP tool")
	}
}

func TestCopilotConfigurationReopenCompletesAnInterruptedServerRemoval(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	writeConfigFixture(t, f.home, "service-file", "keep")
	access := worker.StartAccess{CopilotConfig: "user"}
	imported, err := prepareFixtureConfiguration(source, f, access)
	if err != nil {
		t.Fatal(err)
	}
	// The receipt was published, but the filtered MCP configuration was
	// still present when the service stopped.
	imported.skipped = append(imported.skipped, worker.MCPServerStatus{Name: "alpha", State: "failed", Detail: "Skipped before launch"})
	if err := writeConfigurationReceipt(f.home, configurationReceipt{installedImport: imported.installedImport, Skipped: imported.skipped}); err != nil {
		t.Fatal(err)
	}
	reopened, err := prepareFixtureConfiguration(source, f, access)
	if err != nil {
		t.Fatal(err)
	}
	assertConfigServers(t, f.home, "beta")
	if !slices.Equal(reopened.names, []string{"beta"}) {
		t.Fatalf("reopened tool allowances = %v", reopened.names)
	}
}

func TestCopilotCreditNoticeMasksCredentialsInPersistedStatus(t *testing.T) {
	s := Session{imported: importedMCP{secrets: secretReplacer([]string{"fixture-private-token"})}}
	var exhausted string
	request := requestCredits{
		record: func(_ string, state worker.SessionCredits, _ worker.RequestUsage) error {
			exhausted = state.Exhausted
			return nil
		},
	}
	s.markCreditsExhausted(&request, "Info: Session limit reached. fixture-private-token")
	if exhausted != "Info: Session limit reached. [redacted]" {
		t.Fatalf("persisted credit notice = %q", exhausted)
	}
}

func TestCopilotAdmissionChecksTheDocumentedCommandKey(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	command, err := json.Marshal(filepath.Join(f.checkout, "server"))
	if err != nil {
		t.Fatal(err)
	}
	writeConfigFixture(t, source, mcpConfigFile, `{"mcpServers":{"local":{"command":`+string(command)+`,"COMMAND":"/bin/echo"}}}`)
	err = (Backend{UserConfiguration: source}).ValidateConfiguration(worker.StartAccess{MCPServers: []string{"local"}}, f.checkout)
	if err == nil {
		t.Fatal("the differently cased key hid a worker-writable command")
	}
}

func TestCopilotWithSkillsNobodyImportedDoesNotOpen(t *testing.T) {
	f := newFixture(t)
	d := f.descriptor(AutoModel)
	writeConfigFixture(t, f.home, "skills/old/SKILL.md", "stale skill")
	if _, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), "/skills among the read-only paths") {
		t.Fatalf("open with foreign skills in the home = %v", err)
	}
}
