package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotConfigurationUsesProfileSettingsAndValidatesAdmission(t *testing.T) {
	// It creates the user's Copilot configuration in HOME.
	t.Setenv("HOME", t.TempDir())
	service := capabilityService(t, nil)
	home := filepath.Join(os.Getenv("HOME"), ".copilot")
	if err := os.MkdirAll(filepath.Join(home, "skills", "one"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"skills/one/SKILL.md": "# One",
		"mcp-config.json":     `{"mcpServers":{"alpha":{"type":"local","command":"/bin/echo","env":{"SECRET":"fixture-token"}}}}`,
	} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	profile, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "tools", Runtime: profilePointer(RuntimeCopilot),
		MCPServers: profilePointer([]string{"alpha"}), Skills: profilePointer([]string{"one"})})
	if err != nil {
		t.Fatal(err)
	}
	input := StartInput{Profile: profile.Name, Repository: initStartupTestRepository(t), Task: "Use selected tools."}
	preview, err := service.PreviewWorkerStart(input.Options())
	if err != nil || !reflect.DeepEqual(preview.Skills, []string{"one"}) || !reflect.DeepEqual(preview.MCPServers, []string{"alpha"}) {
		t.Fatalf("profile preview = %+v, %v", preview, err)
	}
	input.MCPServers = []string{"missing"}
	if _, err := service.Start(input); err == nil || !strings.Contains(err.Error(), "available names: alpha") {
		t.Fatalf("start with unknown server = %v", err)
	}
	input.MCPServers = nil
	input.CopilotConfig = "user"
	if _, err := service.Start(input); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("start with user import and a profile selection = %v", err)
	}
	edited, err := service.EditWorkerProfile(WorkerProfileInput{Name: profile.Name, CopilotConfig: profilePointer("user"),
		MCPServers: profilePointer([]string{}), Skills: profilePointer([]string{})})
	if err != nil {
		t.Fatal(err)
	}
	preview, err = service.PreviewWorkerStart(WorkerStartOptions{Profile: edited.Name, Repository: input.Repository})
	if err != nil || preview.CopilotConfig != "user" || len(preview.MCPServers) != 0 || len(preview.Skills) != 0 {
		t.Fatalf("profile switched to user mode = %+v, %v", preview, err)
	}
	input = StartInput{Runtime: RuntimeCodex, Skills: []string{"one"}}
	if _, err := service.PreviewWorkerStart(input.Options()); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("Codex preview with a skill selection = %v", err)
	}
}

func TestCopilotExplicitRemoteServerWithoutCredentialsNamesBothWaysOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	service := capabilityService(t, nil)
	home := filepath.Join(os.Getenv("HOME"), ".copilot")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"mcpServers":{"login":{"type":"http","url":"https://example.invalid","headers":{"Accept":"application/json"}}}}`
	if err := os.WriteFile(filepath.Join(home, "mcp-config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	input := StartInput{Runtime: RuntimeCopilot, Repository: initStartupTestRepository(t), Task: "Use the login server.", MCPServers: []string{"login"}}
	for _, check := range []struct {
		name string
		err  error
	}{
		{"preview", func() error { _, err := service.PreviewWorkerStart(input.Options()); return err }()},
		{"start", func() error { _, err := service.Start(input); return err }()},
	} {
		for _, want := range []string{"no stored credentials", "~/.copilot/mcp-config.json", "select a local (stdio) server"} {
			if check.err == nil || !strings.Contains(check.err.Error(), want) {
				t.Errorf("%s refusal = %v, want %q", check.name, check.err, want)
			}
		}
	}
}

type fixtureMCPStatusSource []worker.MCPServerStatus

func (s fixtureMCPStatusSource) MCPServerStatuses() []worker.MCPServerStatus { return s }

func TestCopilotMCPStatusesReachRequestStatusAndWorkerSnapshots(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, nil)
	statuses := []worker.MCPServerStatus{
		{Name: "alpha", State: "connected"},
		{Name: "beta", State: "failed"},
		{Name: "login", State: "needs-auth", Detail: "Skipped before launch"},
	}
	run := &workerRun{
		worker:          Worker{ID: "worker", Runtime: RuntimeCopilot},
		mcpStatusSource: fixtureMCPStatusSource(statuses),
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	service.workers = append(service.workers, run)
	if got := service.requestWorkerStatusLocked(run, &requestRun{}).MCPServerStatuses; !reflect.DeepEqual(got, statuses) {
		t.Errorf("request MCP statuses = %v, want %v", got, statuses)
	}
	if got := service.workerSnapshotsLocked()[0].MCPServerStatuses; !reflect.DeepEqual(got, statuses) {
		t.Errorf("worker MCP statuses = %v, want %v", got, statuses)
	}
}

func TestCopilotMCPZeroCountsDependOnTheRecordedReleaseAndTransport(t *testing.T) {
	for _, release := range []string{"1.0.125", "1.0.129", "1.0.130"} {
		t.Run(release, func(t *testing.T) {
			f := newCopilotFixture(t)
			copilottest.Set(t, copilottest.VersionVariable, release)
			copilottest.Set(t, copilottest.AgentVersionVariable, release)
			source := filepath.Join(os.Getenv("HOME"), ".copilot")
			if err := os.Mkdir(source, 0o700); err != nil {
				t.Fatal(err)
			}

			config := `{"mcpServers":{
				"local-docs":{"type":"stdio","command":"/bin/echo"},
				"http-docs":{"type":"http","url":"https://example.invalid","headers":{"Authorization":"fixture"}},
				"sse-docs":{"type":"sse","url":"https://example.invalid","headers":{"Authorization":"fixture"}}
			}}`
			if err := os.WriteFile(filepath.Join(source, "mcp-config.json"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			receipt, err := f.service.Start(StartInput{
				Runtime: RuntimeCopilot, Repository: f.repo, Task: "Answer without tools.",
				MCPServers: []string{"local-docs", "http-docs", "sse-docs"},
			})
			if err != nil {
				t.Fatal(err)
			}

			unknown := []MCPServerUse{
				{Server: "local-docs", Reason: copilotUnattributable},
				{Server: "http-docs", Reason: copilotUnattributable},
				{Server: "sse-docs", Reason: copilotUnattributable},
			}
			want := append([]MCPServerUse(nil), unknown...)
			if release == "1.0.129" {
				want[0] = counted("local-docs", 0, 0)
			}

			assertCounts := func(status RequestStatus, want []MCPServerUse) {
				t.Helper()
				if status.Status != completed {
					t.Fatalf("request %s = %s, %s", status.RequestID, status.Status, status.Error)
				}
				if got := status.CoordinatorResult(false).StepSummary.MCPServers; !reflect.DeepEqual(got, want) {
					t.Fatalf("request %s MCP usage = %+v, want %+v", status.RequestID, got, want)
				}
			}
			first := f.wait(t, receipt.RequestID)
			assertCounts(first, want)
			if release == "1.0.129" {
				first.MCPTitleCoverage[0] = "changed by status caller"
				status, err := f.service.Status(receipt.RequestID)
				if err != nil {
					t.Fatal(err)
				}
				assertCounts(status, want)

				warm := f.submit(t, receipt.WorkerID, "Follow up without tools.")
				assertCounts(warm, want)
				if starts := f.starts(t); starts != 1 {
					t.Fatalf("warm follow-up used %d processes, want 1", starts)
				}

				f.endIdleProcess(t, receipt.WorkerID)
				copilottest.Set(t, copilottest.VersionVariable, "1.0.130")
				copilottest.Set(t, copilottest.AgentVersionVariable, "1.0.130")
				replaced := f.submit(t, receipt.WorkerID, "Answer in the new process without tools.")
				assertCounts(replaced, unknown)
				if starts := f.starts(t); starts != 2 {
					t.Fatalf("replacement follow-up used %d processes, want 2", starts)
				}
			}

			f.reopen(t, func() {})
			status, err := f.service.Status(receipt.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			assertCounts(status, want)
		})
	}
}

func TestCopilotConfigurationReportsUnusableServerAndStillAnswers(t *testing.T) {
	for _, test := range []struct {
		scenario string
		state    string
	}{
		{copilottest.ImportedMCPNeedsAuth, "needs-auth"},
		{copilottest.ImportedMCPFails, "failed"},
	} {
		t.Run(test.state, func(t *testing.T) {
			checkCopilotConfigurationContinues(t, test.scenario, test.state)
		})
	}
}

func checkCopilotConfigurationContinues(t *testing.T, scenario, state string) {
	t.Helper()
	f := newCopilotFixture(t, scenario)
	source := filepath.Join(os.Getenv("HOME"), ".copilot")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"mcpServers":{
		"runtime":{"type":"http","url":"https://example.invalid","headers":{"Authorization":"Bearer fixture-runtime-secret"}},
		"skipped":{"type":"http","url":"https://example.invalid"}
	}}`
	if err := os.WriteFile(filepath.Join(source, "mcp-config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.service.Start(StartInput{Runtime: RuntimeCopilot, Repository: f.repo, Task: "Read with MCP.", CopilotConfig: "user"})
	if err != nil {
		t.Fatal(err)
	}
	status := f.wait(t, receipt.RequestID)
	if status.Status != "completed" || !strings.Contains(status.Reply, "Answer: Read with MCP.") {
		t.Fatalf("request = %s, %q, %q", status.Status, status.Reply, status.Error)
	}
	got := status.MCPServerStatuses
	if len(got) != 2 || got[0].Name != "runtime" || got[0].State != state ||
		got[1].Name != "skipped" || got[1].State != "needs-auth" || !strings.Contains(got[1].Detail, "Skipped before launch") {
		t.Fatalf("MCP statuses = %v", got)
	}
	if wire, _ := json.Marshal(status); strings.Contains(string(wire), "fixture-runtime-secret") {
		t.Fatal("status disclosed the imported token")
	}
}

// A Copilot profile still works for a start that names another runtime.
func TestCopilotImportsOfAProfileStayWithCopilot(t *testing.T) {
	t.Parallel()
	options := askedStart{Runtime: RuntimeClaudeCode}.withProfile(WorkerProfile{Runtime: RuntimeCopilot, Skills: []string{"a"}, CopilotConfig: "user"})
	if options.Skills != nil || options.CopilotConfig != "" {
		t.Errorf("another runtime got the skills %q and the configuration %q", options.Skills, options.CopilotConfig)
	}
	options = askedStart{}.withProfile(WorkerProfile{Runtime: RuntimeCopilot, Skills: []string{"a"}})
	if len(options.Skills) != 1 {
		t.Error("the profile's own runtime lost its skills")
	}
}
