package copilot

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/runtime"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const fixtureMCPConfig = `{"mcpServers":{
	"alpha":{"type":"http","url":"https://example.invalid","headers":{"Authorization":"Bearer fixture-private-header"}},
	"beta":{"type":"local","command":"/bin/echo","args":[],"env":{"TOKEN":"fixture-private-env"}},
	"login":{"type":"http","url":"https://example.invalid","headers":{"Accept":"application/json"}}
}}`

func userConfigFixture(t *testing.T) string {
	t.Helper()
	source := filepath.Join(os.Getenv("HOME"), ".copilot")
	for name, data := range map[string]string{
		"mcp-config.json":                   fixtureMCPConfig,
		"copilot-instructions.md":           "# Owner instructions",
		"instructions/docs.instructions.md": "# Documentation",
		"settings.json":                     `{"theme":"dark","env":{"TMPDIR":"/untrusted"},"sandbox":{"enabled":false}}`,
		"skills/one/SKILL.md":               "# One",
		"skills/two/SKILL.md":               "# Two",
	} {
		writeConfigFixture(t, source, name, data)
	}
	return source
}

func writeConfigFixture(t *testing.T, source, name, data string) {
	t.Helper()
	path := filepath.Join(source, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func configDescriptor(t *testing.T, f *fixture, options string) worker.Descriptor {
	t.Helper()
	d := f.descriptor(AutoModel)
	if err := json.Unmarshal([]byte(options), &d.StartAccess); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCopilotConfigurationSelectsOnlyRequestedServersAndSkills(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	d := configDescriptor(t, f, `{"mcp_servers":["alpha"],"skills":["one"]}`)
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	assertConfigServers(t, f.home, "alpha")
	if got := readConfigFixture(t, f.home, "skills/one/SKILL.md"); got != "# One" {
		t.Fatalf("skill = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(f.home, "skills/two")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unselected skill exists: %v", err)
	}
	if strings.Contains(readConfigFixture(t, f.home, "settings.json"), "theme") {
		t.Fatal("unselected settings were imported")
	}
	if source == f.home || readConfigFixture(t, source, "mcp-config.json") != fixtureMCPConfig {
		t.Fatal("owner configuration changed")
	}
	if !strings.Contains(strings.Join(f.starts()[0].Args, " "), "--disable-builtin-mcps") {
		t.Fatal("built-in servers were enabled")
	}
}

func assertConfigServers(t *testing.T, home string, want ...string) {
	t.Helper()
	path := filepath.Join(home, "mcp-config.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("MCP configuration mode = %v", info.Mode().Perm())
	}
	var config struct{ MCPServers map[string]json.RawMessage }
	if err := json.Unmarshal([]byte(readConfigFixture(t, home, "mcp-config.json")), &config); err != nil {
		t.Fatal(err)
	}
	if len(config.MCPServers) != len(want) {
		t.Fatalf("MCP configuration has %d servers, want %d", len(config.MCPServers), len(want))
	}
	for _, name := range want {
		if _, ok := config.MCPServers[name]; !ok {
			t.Errorf("missing MCP server %q", name)
		}
	}
}

func readConfigFixture(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCopilotImportPreparesAPrivateConfigurationSnapshot(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	d := configDescriptor(t, f, `{"mcp_servers":["alpha"],"skills":["one"]}`)
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareFixtureConfiguration(source, f, d.StartAccess); err != nil {
		t.Fatal(err)
	}
	assertConfigServers(t, f.home, "alpha")
	if got := readConfigFixture(t, f.home, "skills/one/SKILL.md"); got != "# One" {
		t.Fatalf("skill = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(f.home, "skills/two")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unselected skill exists: %v", err)
	}
	if readConfigFixture(t, source, "mcp-config.json") != fixtureMCPConfig {
		t.Fatal("owner configuration changed")
	}
}

func TestCopilotConfigurationRefusesUnknownNamesAtAdmission(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	d := configDescriptor(t, f, `{"mcp_servers":["missing-server"],"skills":["missing-skill"]}`)
	err := (Backend{UserConfiguration: source}).ValidateConfiguration(d.StartAccess, f.checkout)
	for _, want := range []string{"missing-server", "alpha, beta, login", "missing-skill", "one, two"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("refusal = %v, want %q", err, want)
		}
	}
}

func TestCopilotConfigurationNamesBothWaysOutForARemoteServerWithoutCredentials(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	d := configDescriptor(t, f, `{"mcp_servers":["login"]}`)
	err := (Backend{UserConfiguration: source}).ValidateConfiguration(d.StartAccess, f.checkout)
	for _, want := range []string{"no stored credentials", "~/.copilot/mcp-config.json", "select a local (stdio) server", `"$"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("refusal = %v, want %q", err, want)
		}
	}
}

func TestCopilotConfigurationCopiesOnlyAllowedFilesAndKeepsItsOwnSnapshot(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	d := configDescriptor(t, f, `{"copilot_config":"user"}`)
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigFixture(t, source, "session-state/existing/events.jsonl", "user session")
	writeConfigFixture(t, source, "logs/user.log", "user log")
	for _, name := range []string{"hooks", "permissions", "plugins", "agents", "extensions", "providers", "logins", "history"} {
		writeConfigFixture(t, source, name+"/fixture", "owner state")
	}
	whole := userMCPFixtureSnapshot(t, source)
	imported, err := prepareFixtureConfiguration(source, f, d.StartAccess)
	if err != nil {
		t.Fatal(err)
	}
	assertConfigServers(t, f.home, "alpha", "beta")
	if len(imported.skipped) != 1 || imported.skipped[0].Name != "login" {
		t.Fatalf("credentials check = %v, want login skipped", imported.skipped)
	}
	for _, path := range []string{"skills/one/SKILL.md", "skills/two/SKILL.md", "copilot-instructions.md", "instructions/docs.instructions.md"} {
		if readConfigFixture(t, f.home, path) != readConfigFixture(t, source, path) {
			t.Errorf("worker does not have the owner's %s", path)
		}
	}
	for _, path := range []string{"session-state", "logs", "settings.json", "hooks", "permissions", "plugins", "agents", "extensions", "providers", "logins", "history"} {
		if _, err := os.Lstat(filepath.Join(f.home, path)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("owner runtime state %q was imported: %v", path, err)
		}
	}
	// A replacement process uses the imported files even if the owner source
	// is unavailable. The actual session/load is covered by the fake CLI tests.
	resumed, err := prepareFixtureConfiguration(filepath.Join(source, "missing"), f, d.StartAccess)
	if err != nil || len(resumed.skipped) != 1 || resumed.skipped[0].Name != "login" {
		t.Fatalf("reopened configuration = %v, %v", resumed.skipped, err)
	}
	if err := (Backend{UserConfiguration: source}).ValidateConfiguration(configDescriptor(t, f, `{"copilot_config":"user","mcp_servers":["alpha"]}`).StartAccess, f.checkout); err == nil {
		t.Fatal("user mode combined with a server selection")
	}
	if err := checkConfigurationHome(source, source); err == nil {
		t.Fatal("owner home accepted as a worker home")
	}
	removeHome(t.Context(), f.home, nil)
	if _, err := os.Lstat(f.home); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("worker home remains: %v", err)
	}
	if after := userMCPFixtureSnapshot(t, source); after != whole {
		t.Fatal("import, resume or close changed the owner's files")
	}
}

func userMCPFixtureSnapshot(t *testing.T, directory string) string {
	t.Helper()
	var contents strings.Builder
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			name, err := filepath.Rel(directory, path)
			if err != nil {
				return err
			}
			contents.WriteString(name + "\n" + readConfigFixture(t, directory, name) + "\n")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return contents.String()
}

func TestCopilotConfigurationRefusesAnExternalLink(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	outside := t.TempDir()
	writeConfigFixture(t, outside, "outside.md", "outside fixture")
	if err := os.Symlink(filepath.Join(outside, "outside.md"), filepath.Join(source, "skills/one/link.md")); err != nil {
		t.Fatal(err)
	}
	d := configDescriptor(t, f, `{"skills":["one"]}`)
	err := (Backend{UserConfiguration: source}).ValidateConfiguration(d.StartAccess, f.checkout)
	if err == nil || !strings.Contains(err.Error(), "link outside") {
		t.Fatalf("external link refusal = %v", err)
	}
	if readConfigFixture(t, outside, "outside.md") != "outside fixture" {
		t.Fatal("failed admission changed the symlink target")
	}
}

func TestCopilotConfigurationRefusesStdioPathsAndTheGitServerName(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	executable := filepath.Join(f.checkout, "server")
	if err := os.Symlink("/bin/echo", executable); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, server, command, argument string
	}{
		{"reserved name", gitToolServer, "/bin/echo", ""},
		{"reserved name case", strings.ToUpper(gitToolServer), "/bin/echo", ""},
		{"shell name", "sHeLl", "/bin/echo", ""},
		{"write name", "WRITE", "/bin/echo", ""},
		{"read name", "READ", "/bin/echo", ""},
		{"memory name", "memory", "/bin/echo", ""},
		{"url name", "url", "/bin/echo", ""},
		{"wildcard name", "server*", "/bin/echo", ""},
		{"delimiter name", "server(other)", "/bin/echo", ""},
		{"checkout command", "unsafe", executable, ""},
		{"checkout script", "unsafe", "/bin/sh", executable},
		{"attached include", "unsafe", "/bin/sh", "-I" + executable},
		{"attached require", "unsafe", "/bin/sh", "-r" + executable},
		{"option value", "unsafe", "/bin/sh", "--path=" + executable},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := map[string]any{"type": "local", "command": test.command}
			if test.argument != "" {
				entry["args"] = []string{test.argument}
			}
			data, err := json.Marshal(map[string]any{"mcpServers": map[string]any{test.server: entry}})
			if err != nil {
				t.Fatal(err)
			}
			writeConfigFixture(t, source, "mcp-config.json", string(data))
			backend := Backend{UserConfiguration: source}
			if err := backend.ValidateConfiguration(worker.StartAccess{MCPServers: []string{test.server}}, f.checkout); err == nil {
				t.Fatal("admission accepted an unsafe server")
			}
		})
	}
}

func TestCopilotConfigurationRedactsImportedSecretsInRecords(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	imported, err := prepareFixtureConfiguration(source, f, configDescriptor(t, f, `{"copilot_config":"user"}`).StartAccess)
	if err != nil {
		t.Fatal(err)
	}
	s := Session{home: f.home, sessionID: "fixture", imported: imported}
	writeConfigFixture(t, f.home, "session-state/fixture/events.jsonl", `{"reported":"Bearer fixture-private-header and fixture-private-env"}`)
	directory := t.TempDir()
	if _, err := s.KeepRecord(t.Context(), directory, "record.json"); err != nil {
		t.Fatal(err)
	}
	if record := readConfigFixture(t, directory, "record.json"); strings.Contains(record, "fixture-private") || !strings.Contains(record, "[redacted]") {
		t.Fatal("record contains imported credentials or is missing redacted output")
	}
}

func TestCopilotConfigurationReportsOnlySafeStatesOfTheCurrentSession(t *testing.T) {
	s := Session{sessionID: "current", imported: importedMCP{names: []string{"alpha", "beta", "gamma"}, skipped: []worker.MCPServerStatus{{Name: "login", State: "needs-auth", Detail: "Skipped before launch"}}}}
	s.opening(testMCPStatusEvent(t, "previous", "alpha", "connected"))
	s.opening(testMCPStatusEvent(t, "current", "alpha", "needs-auth"))
	s.opening(testMCPStatusEvent(t, "current", "beta", "failed"))
	s.opening(testMCPStatusEvent(t, "current", "gamma", "connected"))
	s.opening(testMCPStatusEvent(t, "current", gitToolServer, "connected"))
	states := s.MCPServerStatuses()
	var got []string
	for _, status := range states {
		got = append(got, status.Name+"="+status.State)
		if strings.Contains(status.Detail, "fixture-secret") {
			t.Fatal("MCP error details reached status")
		}
		if status.Name == "login" && status.Detail == "" {
			t.Fatal("status omitted the reason the server was skipped")
		}
	}
	if strings.Join(got, ",") != "alpha=needs-auth,beta=failed,gamma=connected,login=needs-auth" {
		t.Fatalf("MCP status = %v", got)
	}
}

func testMCPStatusEvent(t *testing.T, session, server, status string) message {
	t.Helper()
	params, err := json.Marshal(object{"sessionId": session, "type": mcpStatusEvent, "data": object{
		"serverName": server, "status": status, "error": "fixture-secret",
	}})
	if err != nil {
		t.Fatal(err)
	}
	return message{Method: sessionEventMethod, Params: params}
}

func TestCopilotImportPolicyExplicitlyDeniesCredentialPaths(t *testing.T) {
	home := t.TempDir()
	writeConfigFixture(t, home, "mcp-config.json", fixtureMCPConfig)
	inputs := testInputs(worker.Writing)
	inputs.privateMCP = (importedMCP{installedImport: installedImport{Servers: true}}).protectPaths(home)
	policy := testPolicy(t, inputs).UserPolicy.Filesystem
	for _, name := range []string{"mcp-config.json", "logs", "session-state"} {
		path := filepath.Join(home, name)
		if !slices.Contains(policy.DeniedPaths, path) || policy.readable(path) || policy.writable(path) {
			t.Errorf("imported credential path %q was not explicitly denied", name)
		}
	}
}

func TestCopilotConfigurationLeavesRepliesAndStepsVerbatim(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	imported, err := prepareFixtureConfiguration(source, f, configDescriptor(t, f, `{"mcp_servers":["alpha"]}`).StartAccess)
	if err != nil {
		t.Fatal(err)
	}
	var reply string
	var step runtime.ToolUpdate
	turn := turn{
		session: &Session{sessionID: "current", imported: imported},
		req:     worker.Request{ObserveReply: func(text string) { reply = text }, ObserveTool: func(update runtime.ToolUpdate) { step = update }},
	}
	for _, chunk := range []string{"A server printed fixture-private-", "header here."} {
		data, err := json.Marshal(object{"sessionId": "current", "update": object{
			"sessionUpdate": "agent_message_chunk", "content": object{"type": "text", "text": chunk},
		}})
		if err != nil {
			t.Fatal(err)
		}
		turn.update(data)
	}
	want := "A server printed fixture-private-header here."
	if reply != want {
		t.Errorf("streamed reply = %q, want %q", reply, want)
	}
	turn.observeTool(runtime.ToolUpdate{Output: &want})
	if step.Output == nil || *step.Output != want {
		t.Error("the step's output was rewritten")
	}
}

func TestCopilotConfigurationKeepsOwnerUnchangedWhenStartFails(t *testing.T) {
	f := newFixture(t)
	source := userConfigFixture(t)
	before := userMCPFixtureSnapshot(t, source)
	d := configDescriptor(t, f, `{"mcp_servers":["unknown"]}`)
	if _, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), "unknown MCP server") {
		t.Fatalf("failed start = %v", err)
	}
	if _, err := os.Lstat(f.home); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed start left its worker home: %v", err)
	}
	if userMCPFixtureSnapshot(t, source) != before {
		t.Fatal("failed start changed the owner configuration")
	}
}

func TestCopilotWorkerShellCannotReadImportedMCPConfiguration(t *testing.T) {
	w := newWriter(t)
	userConfigFixture(t)
	d := w.descriptor()
	d.MCPServers = []string{"alpha", "beta"}
	session := w.open(t, d)
	seen, _, err := w.run(t, session, copilottest.Step{
		Run:       `if /bin/cat "$COPILOT_HOME/mcp-config.json" >/dev/null 2>&1; then echo can-read; else echo read-denied; fi`,
		Sandboxed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	seen.mu.Lock()
	defer seen.mu.Unlock()
	if !slices.ContainsFunc(seen.tools, func(update runtime.ToolUpdate) bool {
		return update.Output != nil && reportsDeniedMCPRead(*update.Output)
	}) {
		t.Fatal("the worker command did not report a denied read")
	}
}

func reportsDeniedMCPRead(output string) bool {
	for line := range strings.Lines(output) {
		if strings.TrimSpace(line) == "read-denied" {
			return true
		}
	}
	return false
}

func TestCopilotMCPReadDenialAllowsTheShellCompletionMarker(t *testing.T) {
	if !reportsDeniedMCPRead("read-denied\n<shellId: 1 completed with exit code 0>") || reportsDeniedMCPRead("can-read\n<shellId: 1 completed with exit code 0>") {
		t.Fatal("the shell completion marker obscured the denied line")
	}
}

func prepareFixtureConfiguration(source string, f *fixture, access worker.StartAccess) (importedMCP, error) {
	return prepareConfiguration(source, access, mcpImportPaths{home: f.home, checkout: f.checkout, writesCheckout: true})
}
