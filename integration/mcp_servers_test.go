package integration

import (
	"context"
	"encoding/json"
	"maps"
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

func TestCodexChosenMCPServersRefuseUnsafeThreadStarts(t *testing.T) {
	tests := []struct {
		name, config, want string
	}{
		{"unknown server", mcpServerFixtureConfig, `unknown Codex MCP server "missing"; available names: ["alpha" "beta"]`},
		{"unreadable configuration", `{"error":{"code":-32603,"message":"invalid header fixture-private-header"}}`, "config/read: Codex App Server returned JSON-RPC error -32603"},
		{"invalid configuration", `{"error":{"code":-32603,"message":"invalid configuration: fixture-private-argument"}}`, "config/read: invalid configuration (Codex JSON-RPC error -32603)"},
		{"missing configuration", `{"result":{}}`, "did not return the effective configuration"},
		{"malformed server table", `{"result":{"config":{"mcp_servers":"fixture-private-env"}}}`, "read Codex configuration for MCP server selection"},
		{"dotted server name", `{"result":{"config":{"mcp_servers":{"missing":{},"cannot.override":{}}}}}`, `MCP server "cannot.override" cannot be overridden`},
	}
	dir := setupMCPServerFixture(t, mcpServerFixtureConfig)
	service, _, repo, state := openMCPServerService(t, dir)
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
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(tt.config), 0600); err != nil {
				t.Fatal(err)
			}
			input := core.StartInput{Repository: repo, Task: independent, MCPServers: []string{"missing"}}
			receipt := startMCPServerWorker(t, service, input)
			status := waitForMCPServerRequest(t, service, receipt.RequestID)
			if status.Status != "failed" || !strings.Contains(status.Error, tt.want) {
				t.Fatalf("status = %+v, want failed with %q", status, tt.want)
			}
			if strings.Contains(status.Error+status.Reply, "fixture-private-") {
				t.Fatal("request exposed MCP configuration values")
			}
			if strings.Contains(readFile(t, filepath.Join(state, receipt.RequestID+".json")), "fixture-private-") {
				t.Fatal("record contains MCP configuration values")
			}
			assertMCPThreadOpen(t, dir, nil)
		})
	}
	if strings.Contains(readFile(t, stderr.Name()), "fixture-private-") {
		t.Fatal("App Server diagnostics exposed MCP configuration values")
	}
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
	start(`{"mcp_servers":["alpha"]}`)
	assertMCPThreadOpen(t, dir, map[string]bool{"alpha": true, "beta": false})
	start(`{"mcp_servers":["alpha","beta"]}`)
	assertMCPThreadOpen(t, dir, map[string]bool{"alpha": true, "beta": true})
	start(`{"mcp_servers":[]}`)
	assertMCPThreadOpen(t, dir, map[string]bool{"alpha": false, "beta": false})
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
	got, err := service.WaitStatus(ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func setupMCPServerFixture(t *testing.T, config string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_TEST_MCP_FIXTURE", dir)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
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
	var config map[string]json.RawMessage
	wire := readFile(t, paths[0])
	if err := json.Unmarshal([]byte(wire), &config); err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool)
	for key, value := range config {
		if !strings.HasPrefix(key, "mcp_servers") {
			continue
		}
		server, ok := strings.CutPrefix(key, "mcp_servers.")
		server, enabledKey := strings.CutSuffix(server, ".enabled")
		if !ok || !enabledKey || (string(value) != "true" && string(value) != "false") {
			t.Fatalf("unexpected MCP override: %s = %s", key, value)
		}
		got[server] = string(value) == "true"
	}
	if !maps.Equal(got, want) {
		t.Fatalf("MCP overrides = %v, want %v", got, want)
	}
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
}
