package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

const mcpServerFixtureConfig = `{"result":{"config":{"mcp_servers":{
	"alpha":{"enabled":false,"command":"fixture-private-command","args":["fixture-private-argument"],"env":{"KEY":"fixture-private-env"}},
	"beta":{"http_headers":{"Authorization":"fixture-private-header"}}
}}}}`

func TestCodexChosenMCPServersRefuseStartAndPreview(t *testing.T) {
	tests := []struct {
		name, config, want string
	}{
		{"unknown server", mcpServerFixtureConfig, `unknown Codex MCP server "missing"; available names: ["alpha" "beta" "codex_apps" "plugin-off" "plugin-on"]`},
		{"unreadable configuration", `{"error":{"code":-32603,"message":"invalid header fixture-private-header"}}`, "config/read: Codex App Server returned JSON-RPC error -32603"},
		{"invalid configuration", `{"error":{"code":-32603,"message":"invalid configuration: fixture-private-argument"}}`, "config/read: invalid configuration (Codex JSON-RPC error -32603)"},
		{"missing configuration", `{"result":{}}`, "did not return the effective configuration"},
		{"malformed server table", `{"result":{"config":{"mcp_servers":"fixture-private-env"}}}`, "read Codex configuration for MCP server selection"},
	}
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	service, _, repo, _ := openMCPServerService(t, dir)
	stderr, err := os.Create(filepath.Join(dir, "app-server.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = stderr
	defer func() {
		os.Stderr = previousStderr
		stderr.Close()
	}()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeMCPServerFixture(t, dir, "config", tt.config)
			input := core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"missing"}}
			receipt, err := service.Start(input)
			if err == nil || !strings.Contains(err.Error(), tt.want) || receipt.WorkerID != "" {
				t.Errorf("start = %+v, %v, want refusal with %q", receipt, err, tt.want)
			}
			_, previewErr := service.PreviewWorkerStart(input.Options())
			if err == nil || previewErr == nil || previewErr.Error() != err.Error() {
				t.Errorf("preview = %v, want same refusal as start (%v)", previewErr, err)
			}
			for _, problem := range []error{err, previewErr} {
				if problem != nil && strings.Contains(problem.Error(), "fixture-private-") {
					t.Fatal("refusal exposed MCP configuration values")
				}
			}
			if workers := service.ListWorkers("", true).Workers; len(workers) != 0 {
				t.Fatal("refused start created a worker")
			}
			assertMCPThreadOpen(t, dir, nil)
		})
	}
	if strings.Contains(readFile(t, stderr.Name()), "fixture-private-") {
		t.Fatal("App Server diagnostics exposed MCP configuration values")
	}
}

func TestCodexChosenMCPServersAreCheckedAgainAtThreadOpen(t *testing.T) {
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	writeMCPServerFixture(t, dir, "thread-config", `{"result":{"config":{"mcp_servers":{"beta":{}}}}}`)
	service, _, repo, state := openMCPServerService(t, dir)
	receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"alpha"}})
	assertMCPServerRequestFailed(t, service, state, receipt.RequestID, `unknown Codex MCP server "alpha"; available names: ["beta" "codex_apps" "plugin-off" "plugin-on"]`)
	assertMCPThreadOpen(t, dir, nil)
}

func TestCodexChosenMCPServersRefuseRestartBeforeCancel(t *testing.T) {
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	service, _, repo, _ := openMCPServerService(t, dir)
	receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: pendingQuestionTask, MCPServers: []string{"alpha"}})
	pollUntil(t, func() bool {
		got, _ := service.Status(receipt.RequestID)
		return len(got.Questions) > 0
	})
	writeMCPServerFixture(t, dir, "config", `{"result":{"config":{"mcp_servers":{"beta":{}}}}}`)
	restarted, err := service.RestartRequest(t.Context(), core.RestartInput{RequestID: receipt.RequestID, Runtime: core.RuntimeCodex})
	want := `unknown Codex MCP server "alpha"; available names: ["beta" "codex_apps" "plugin-off" "plugin-on"]`
	if !errors.Is(err, core.ErrRestartRefused) || !strings.Contains(err.Error(), want) || restarted.CanceledRequestID != "" {
		t.Fatalf("restart = %+v, %v, want refusal with %q", restarted, err, want)
	}
	got, err := service.Status(receipt.RequestID)
	if err != nil || got.Status != "working" || len(got.Questions) == 0 {
		t.Fatalf("request = %+v, %v, want it to keep running", got, err)
	}
}

func TestCodexChosenMCPServersRequireUnselectedServersToBeDisabled(t *testing.T) {
	for _, tt := range []struct {
		name, response, want string
	}{
		{"active plugin on second page", `{"result":{"data":[{"name":"unselected","pluginId":"fixture-plugin","runtimeStatus":"connected","tools":[{"description":"fixture-private-tool"}]}]}}`, `Codex MCP server "unselected" stays active outside the selection (plugin "fixture-plugin", managed configuration, or a change during start)`},
		{"null status", `{"result":{"data":[{"name":"unselected","runtimeStatus":null}]}}`, `Codex MCP server "unselected" stays active outside the selection`},
		{"missing status", `{"result":{"data":[{"name":"unselected"}]}}`, `Codex MCP server "unselected" stays active outside the selection`},
		{"disabled", `{"result":{"data":[{"name":"unselected","runtimeStatus":"disabled"}]}}`, ""},
		{"no server list", `{"result":{}}`, "mcpServerStatus/list: Codex did not return the MCP servers"},
		{"RPC error", `{"error":{"code":-32603,"message":"fixture-private-status"}}`, "mcpServerStatus/list: Codex App Server returned JSON-RPC error -32603"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
			writeMCPServerFixture(t, dir, "status", `{"result":{"data":[{"name":"alpha","runtimeStatus":"connected"},{"name":"beta","runtimeStatus":"disabled"}],"nextCursor":"next"}}`)
			writeMCPServerFixture(t, dir, "status-next", tt.response)
			service, _, repo, state := openMCPServerService(t, dir)
			receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"alpha"}})
			if tt.want != "" {
				assertMCPServerRequestFailed(t, service, state, receipt.RequestID, tt.want)
				return
			}
			if got := waitForMCPServerRequest(t, service, receipt.RequestID); got.Status != "completed" {
				t.Fatalf("request = %+v, want completed", got)
			}
		})
	}
}

func TestCodexChosenMCPServersMustBeOnInTheThread(t *testing.T) {
	for name, status := range map[string]string{
		"missing":  `{"result":{"data":[]}}`,
		"disabled": `{"result":{"data":[{"name":"plugin-off","runtimeStatus":"disabled"}]}}`,
		"null":     `{"result":{"data":[{"name":"plugin-off","runtimeStatus":null}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
			writeMCPServerFixture(t, dir, "status", status)
			service, _, repo, state := openMCPServerService(t, dir)
			receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"plugin-off"}})
			assertMCPServerRequestFailed(t, service, state, receipt.RequestID, `selected Codex MCP server "plugin-off" is not available`)
		})
	}
}

// A project that becomes trusted with the worker's thread cannot put its own
// server in the place of the selected one.
func TestCodexChosenMCPServersRefuseAProjectServerWithTheNameOfAPluginServer(t *testing.T) {
	dir := setupMCPServerFixture(t, `{"result":{"config":{"mcp_servers":{"alpha":{}}},"layers":[
		{"name":{"type":"project"},"disabledReason":"project trust is unset","config":{"mcp_servers":{"plugin-on":{}}}}
	]}}`)
	service, _, repo, state := openMCPServerService(t, dir)
	chosen := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"plugin-on"}})
	assertMCPServerRequestFailed(t, service, state, chosen.RequestID, `Codex MCP server "plugin-on" is ambiguous`)
	assertMCPThreadOpen(t, dir, nil)

	other := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"alpha"}})
	if got := waitForMCPServerRequest(t, service, other.RequestID); got.Status != "completed" {
		t.Fatalf("request = %+v, want completed without the project's server", got)
	}
}

// A configured server can take the name of the built-in one. Only one of them
// may run then.
func TestCodexChosenMCPServersKeepTheBuiltInServerOffForAConfiguredOneOfItsName(t *testing.T) {
	dir := setupMCPServerFixture(t, `{"result":{"config":{"mcp_servers":{"codex_apps":{}}}}}`)
	service, _, repo, _ := openMCPServerService(t, dir)
	receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"codex_apps"}})
	if got := waitForMCPServerRequest(t, service, receipt.RequestID); got.Status != "completed" {
		t.Fatalf("request = %+v, want completed", got)
	}

	threads, err := filepath.Glob(filepath.Join(dir, "thread.*"))
	if err != nil || len(threads) != 1 {
		t.Fatalf("threads = %v, %v, want one", threads, err)
	}
	var config mcpFixtureThread
	if err := json.Unmarshal([]byte(readFile(t, threads[0])), &config); err != nil {
		t.Fatal(err)
	}
	if config.Apps == nil || *config.Apps || !config.Servers["codex_apps"].or(false) {
		t.Fatalf("thread = %+v, want only the configured server on", config)
	}
}

func TestCodexChosenMCPServersRedactModelListErrorsInAFollowUp(t *testing.T) {
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	service, _, repo, state := openMCPServerService(t, dir)
	receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"alpha"}})
	if got := waitForMCPServerRequest(t, service, receipt.RequestID); got.Status != "completed" {
		t.Fatalf("request = %+v, want completed", got)
	}

	writeMCPServerFixture(t, dir, "models", `{"error":{"code":-32603,"message":"fixture-private-models"}}`)
	effort := "low"
	next, err := service.Submit(core.SubmitInput{WorkerID: receipt.WorkerID, Task: independent, Effort: &effort}, core.Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	assertMCPServerRequestFailed(t, service, state, next.RequestID, "model/list: Codex App Server returned JSON-RPC error -32603")
}

func TestCodexChosenMCPServersRedactInitializeErrors(t *testing.T) {
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	writeMCPServerFixture(t, dir, "initialize", `{"error":{"code":-32603,"message":"fixture-private-initialize"}}`)
	service, _, repo, state := openMCPServerService(t, dir)
	receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{}})
	assertMCPServerRequestFailed(t, service, state, receipt.RequestID, "initialize: Codex App Server returned JSON-RPC error -32603")
}

func TestCodexChosenMCPServersRedactHistoryInjectionErrors(t *testing.T) {
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	service, reopen, repo, state := openMCPServerService(t, dir)
	first := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{}})
	if got := waitForMCPServerRequest(t, service, first.RequestID); got.Status != "completed" {
		t.Fatalf("request = %+v, want completed", got)
	}
	service = reopen()
	writeMCPServerFixture(t, dir, "inject", `{"error":{"code":-32603,"message":"fixture-private-history"}}`)
	next, err := service.Submit(core.SubmitInput{WorkerID: first.WorkerID, Task: independent}, core.Coordinator)
	if err != nil {
		t.Fatal(err)
	}
	assertMCPServerRequestFailed(t, service, state, next.RequestID, "thread/inject_items: Codex App Server returned JSON-RPC error -32603")
}

func TestCodexChosenMCPServersSurviveReopeningAndRestart(t *testing.T) {
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	service, reopen, repo, state := openMCPServerService(t, dir)
	for _, tc := range []struct {
		id       string
		selected []string
		want     map[string]bool
	}{
		{"chosen", []string{"alpha"}, map[string]bool{"alpha": true, "beta": false}},
		{"empty", []string{}, map[string]bool{"alpha": false, "beta": false}},
	} {
		profile := core.WorkerProfileInput{Name: tc.id, MCPServers: &tc.selected}
		if _, err := service.SaveWorkerProfile(profile); err != nil {
			t.Fatal(err)
		}
		input := core.StartInput{Repository: repo, Task: independent, SubmissionID: tc.id, Profile: tc.id}
		preview, err := service.PreviewWorkerStart(input.Options())
		if err != nil || !reflect.DeepEqual(preview.MCPServers, tc.selected) {
			t.Fatalf("preview = %+v, %v; want MCP servers %#v", preview, err, tc.selected)
		}
		if len(tc.selected) == 0 {
			input.MCPServers = []string{}
		}
		first := startMCPServerWorker(t, service, input)
		completed := func(id string) {
			t.Helper()
			got := waitForMCPServerRequest(t, service, id)
			if got.Status != "completed" || !reflect.DeepEqual(got.MCPServers, tc.selected) {
				t.Fatalf("request = %+v, want completed with MCP servers %#v", got, tc.selected)
			}
			if strings.Contains(readFile(t, filepath.Join(state, id+".json")), "fixture-private-") {
				t.Fatal("record contains MCP configuration values")
			}
		}
		completed(first.RequestID)
		assertMCPThreadOpen(t, dir, tc.want)

		submit := func(task string) core.Receipt {
			t.Helper()
			receipt, err := service.Submit(core.SubmitInput{WorkerID: first.WorkerID, Task: task}, core.Coordinator)
			if err != nil {
				t.Fatal(err)
			}
			return receipt
		}
		completed(submit(independent).RequestID)
		assertMCPThreadOpen(t, dir, nil)

		service = reopen()
		if replay := startMCPServerWorker(t, service, input); !reflect.DeepEqual(replay, first) {
			t.Fatalf("replayed receipt = %+v, want %+v", replay, first)
		}
		if input.MCPServers != nil {
			omitted := input
			omitted.MCPServers = nil
			if _, err := service.Start(omitted); err == nil || !strings.Contains(err.Error(), "different submission") {
				t.Fatalf("start replay with the selection omitted: %v", err)
			}
		}
		if profile, err := service.WorkerProfile(tc.id); err != nil || !reflect.DeepEqual(profile.MCPServers, tc.selected) {
			t.Fatalf("restored profile = %+v, %v; want MCP servers %#v", profile, err, tc.selected)
		}
		if _, err := service.RemoveWorkerProfile(tc.id); err != nil {
			t.Fatal(err)
		}
		running := submit(pendingQuestionTask)
		pollUntil(t, func() bool {
			got, _ := service.Status(running.RequestID)
			return len(got.Questions) > 0
		})
		assertMCPThreadOpen(t, dir, tc.want)

		restarted, err := service.RestartRequest(t.Context(), core.RestartInput{RequestID: running.RequestID, Runtime: core.RuntimeCodex})
		if err != nil {
			t.Fatal(err)
		}
		pollUntil(t, func() bool {
			got, _ := service.Status(restarted.RequestID)
			return len(got.Questions) > 0
		})
		got, err := service.Status(restarted.RequestID)
		if err != nil || !reflect.DeepEqual(got.MCPServers, tc.selected) {
			t.Fatalf("restarted request = %+v, %v; want MCP servers %#v", got, err, tc.selected)
		}
		assertMCPThreadOpen(t, dir, tc.want)
		if _, err := service.Cancel(restarted.WorkerID, core.CancelOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCodexChosenMCPServersAtThreadStart(t *testing.T) {
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	service, _, repo, _ := openMCPServerService(t, dir)
	start := func(selection string) {
		t.Helper()
		input := core.StartInput{Repository: repo, Task: independent}
		if err := json.Unmarshal([]byte(selection), &input); err != nil {
			t.Fatal(err)
		}
		if got := waitForMCPServerRequest(t, service, startMCPServerWorker(t, service, input).RequestID); got.Status != "completed" {
			t.Fatalf("start %s: %+v", selection, got)
		}
	}
	start(`{}`)
	assertMCPThreadOpen(t, dir, map[string]bool{})
	assertMCPFixtureCalls(t, dir, "status-read", 0)
	assertMCPFixtureCalls(t, dir, "process", 1)
	assertMCPFixtureCalls(t, dir, "discovery", 0)
	start(`{"mcp_servers":["alpha"]}`)
	assertMCPThreadOpen(t, dir, map[string]bool{"alpha": true, "beta": false})
	start(`{"mcp_servers":["alpha","beta"]}`)
	assertMCPThreadOpen(t, dir, map[string]bool{"alpha": true, "beta": true})
	// A check before the start, the list for the worker's thread, the worker.
	assertMCPFixtureCalls(t, dir, "process", 7)
	start(`{"mcp_servers":[]}`)
	assertMCPThreadOpen(t, dir, map[string]bool{"alpha": false, "beta": false})
	assertMCPFixtureCalls(t, dir, "process", 9)
	assertMCPFixtureCalls(t, dir, "status-read", 3)
}

func TestCodexChosenMCPServersIncludeTheOnesCodexAdds(t *testing.T) {
	for _, name := range []string{"codex_apps", "plugin-on", "plugin-off"} {
		t.Run(name, func(t *testing.T) {
			dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
			service, _, repo, _ := openMCPServerService(t, dir)
			receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{name}})
			if got := waitForMCPServerRequest(t, service, receipt.RequestID); got.Status != "completed" {
				t.Fatalf("request = %+v, want completed", got)
			}
			assertMCPThreadOpen(t, dir, map[string]bool{"alpha": false, "beta": false, name: true})
		})
	}
}

func TestCodexChosenMCPServersUseNestedKeysForLiteralNames(t *testing.T) {
	dir := setupMCPServerFixture(t, `{"result":{"config":{"mcp_servers":{"a.b":{},"c":{}}}}}`)
	service, _, repo, _ := openMCPServerService(t, dir)
	receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"c"}})
	if got := waitForMCPServerRequest(t, service, receipt.RequestID); got.Status != "completed" {
		t.Fatalf("request = %+v, want completed", got)
	}
	assertMCPThreadOpen(t, dir, map[string]bool{"a.b": false, "c": true})
}

func TestCodexChosenMCPServersAlsoDisableServersFromNewlyTrustedProjectLayers(t *testing.T) {
	dir := setupMCPServerFixture(t, `{"result":{"config":{"mcp_servers":{"alpha":{}}},"layers":[
		{"name":{"type":"project"},"disabledReason":"project trust is unset","config":{"mcp_servers":{"project-server":{}}}}
	]}}`)
	service, _, repo, _ := openMCPServerService(t, dir)
	receipt := startMCPServerWorker(t, service, core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"alpha"}})
	if got := waitForMCPServerRequest(t, service, receipt.RequestID); got.Status != "completed" {
		t.Fatalf("start: %+v", got)
	}
	assertMCPThreadOpen(t, dir, map[string]bool{"alpha": true, "project-server": false})
}

// Exercise the real service and its stdio runtime without opening sockets.
func openMCPServerService(t *testing.T, dir string) (*core.Service, func() *core.Service, string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("BETTER_ORCHESTRATOR_NO_ALERTS", "1")
	t.Setenv("BETTER_ORCHESTRATOR_TEST_SESSION_FIXTURE", "1")
	fixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary := scriptedAppServerLauncher(t, dir, fixture)
	repo, state := t.TempDir(), t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "-qm", "Initial checkout", "--allow-empty"}} {
		if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	open := func() (*core.Service, func()) {
		ctx, cancel := context.WithCancel(t.Context())
		s, err := core.NewService(ctx, state, binary, "")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		stop := func() {
			cancel()
			s.WaitForShutdown()
		}
		t.Cleanup(stop)
		return s, stop
	}
	first, stop := open()
	reopen := func() *core.Service {
		stop()
		next, nextStop := open()
		stop = nextStop
		return next
	}
	return first, reopen, repo, state
}

func startMCPServerWorker(t *testing.T, service *core.Service, input core.StartInput) core.Receipt {
	t.Helper()
	receipt, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func waitForMCPServerRequest(t *testing.T, service *core.Service, id string) core.RequestStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	got, err := service.WaitStatus(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func setupMCPServerFixture(t *testing.T, config string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_TEST_MCP_FIXTURE", dir)
	writeMCPServerFixture(t, dir, "config", config)
	return dir
}

func writeMCPServerFixture(t *testing.T, dir, name, response string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(response), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertMCPFixtureCalls(t *testing.T, dir, name string, want int) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, name+".*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != want {
		t.Errorf("App Server fixture recorded %d %s entries, want %d", len(paths), name, want)
	}
}

func assertMCPServerRequestFailed(t *testing.T, service *core.Service, state, id, want string) {
	t.Helper()
	status := waitForMCPServerRequest(t, service, id)
	if strings.Contains(status.Error+status.Reply, "fixture-private-") {
		t.Fatal("request exposed MCP configuration values")
	}
	if strings.Contains(readFile(t, filepath.Join(state, id+".json")), "fixture-private-") {
		t.Fatal("record contains MCP configuration values")
	}
	if status.Status != "failed" || !strings.Contains(status.Error, want) || status.Reply != "" {
		t.Fatalf("status = %+v, want failed with %q and no reply", status, want)
	}
}

func assertMCPThreadOpen(t *testing.T, dir string, want map[string]bool) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "thread.*"))
	if err != nil {
		t.Fatal(err)
	}
	if want == nil {
		if len(paths) != 0 {
			t.Fatalf("App Server opened %d threads, want none", len(paths))
		}
		return
	}
	if len(paths) != 1 {
		t.Fatalf("App Server opened %d threads, want one", len(paths))
	}
	var got mcpFixtureThread
	wire := readFile(t, paths[0])
	if err := json.Unmarshal([]byte(wire), &got); err != nil {
		t.Fatal(err)
	}
	got.Projects = nil
	// A thread without a selection leaves every server to Codex. A selection
	// turns each server on or off, also those Codex adds to the configured ones.
	var expected mcpFixtureThread
	if len(want) > 0 {
		enabled := func(value bool) mcpServerSwitch { return mcpServerSwitch{Enabled: &value} }
		expected.Apps = enabled(want[fixtureAppsServer]).Enabled
		plugin := expected.Plugins[fixturePlugin]
		plugin.Servers = make(map[string]mcpServerSwitch)
		for name := range fixturePluginServers {
			plugin.Servers[name] = enabled(want[name])
		}
		expected.Plugins = map[string]struct {
			Servers map[string]mcpServerSwitch `json:"mcp_servers"`
		}{fixturePlugin: plugin}
		expected.Servers = make(map[string]mcpServerSwitch)
		for name, on := range want {
			if _, ok := plugin.Servers[name]; !ok && name != fixtureAppsServer {
				expected.Servers[name] = enabled(on)
			}
		}
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("MCP overrides = %s, want %v", wire, want)
	}
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
}
