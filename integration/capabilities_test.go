package integration

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// capabilityOf returns the description of one runtime and role.
func capabilityOf(t *testing.T, report core.RuntimeCapabilityReport, runtime core.Runtime, role string) (core.RuntimeCapabilities, worker.Capabilities) {
	t.Helper()
	for _, entry := range report.Runtimes {
		if entry.Runtime != runtime {
			continue
		}
		for _, described := range entry.Roles {
			if described.Role == role {
				return entry, described.Capabilities
			}
		}
	}
	t.Fatalf("no description of %s %s in %+v", runtime, role, report)
	return core.RuntimeCapabilities{}, worker.Capabilities{}
}

// runtime_capabilities answers the same in a private session, through the
// shared MCP and on the CLI, takes the version from the runtime's --version
// (the OpenCode fixture answers like OpenCode 2.4.1, which has no steering),
// and agrees with the flags list_workers shows for a running worker of that
// runtime and role.
func TestRuntimeCapabilitiesAgreeWithTheRunningWorkerInEveryClient(t *testing.T) {
	h := newOpenCodeFixture(t)
	private := connectSession(h, "Capabilities")
	shared := connectMCP(h)

	active := mcpJSON[testReceipt](h, private, "start_worker", map[string]any{"repository": h.repo, "runtime": "opencode", "task": "Wait for cancel."})
	pollUntil(t, func() bool {
		return mcpJSON[core.RequestStatus](h, private, "request_status", map[string]any{"request_id": active.RequestID}).Reply != ""
	})
	workers := mcpJSON[core.WorkerList](h, private, "list_workers", map[string]any{}).Workers
	if len(workers) != 1 || workers[0].SendNowUnavailable == "" || workers[0].InterruptUnavailable != "" {
		t.Fatalf("workers = %+v", workers)
	}
	arguments := map[string]any{"runtime": "opencode", "role": "read-only"}

	reports := map[string]core.RuntimeCapabilityReport{
		"private session": mcpJSON[core.RuntimeCapabilityReport](h, private, "runtime_capabilities", arguments),
		"shared MCP":      mcpJSON[core.RuntimeCapabilityReport](h, shared, "runtime_capabilities", arguments),
		"CLI":             cliJSON[core.RuntimeCapabilityReport](h, "capabilities", "--runtime", "opencode", "--role", "read-only"),
	}
	for client, report := range reports {
		entry, capabilities := capabilityOf(t, report, core.RuntimeOpenCode, "read-only")
		if len(report.Runtimes) != 1 || len(entry.Roles) != 1 || entry.Version != "opencode v2.4.1" {
			t.Errorf("%s: report = %+v", client, report)
		}
		if capabilities.SendNow.Support != worker.Unsupported || capabilities.SendNow.Reason != workers[0].SendNowUnavailable {
			t.Errorf("%s: Send now = %+v, but list_workers says %q", client, capabilities.SendNow, workers[0].SendNowUnavailable)
		}
		if capabilities.InterruptAndSend.Support != worker.Supported || capabilities.InterruptAndSend.Refusal() != workers[0].InterruptUnavailable {
			t.Errorf("%s: interrupt = %+v, but list_workers says %q", client, capabilities.InterruptAndSend, workers[0].InterruptUnavailable)
		}
	}
	mcpJSON[core.CancelResult](h, private, "cancel_worker", map[string]any{"worker_id": active.WorkerID})
}

// The start validators refuse what the description says no to, with its reason.
func TestStartRefusesWhatRuntimeCapabilitiesSaysNoTo(t *testing.T) {
	h := newOpenCodeFixture(t)
	session := connectSession(h, "Validators")
	report := mcpJSON[core.RuntimeCapabilityReport](h, session, "runtime_capabilities", map[string]any{"runtime": "opencode", "role": "read-only"})
	_, capabilities := capabilityOf(t, report, core.RuntimeOpenCode, "read-only")
	if capabilities.SimulatorTests.Support != worker.Unsupported {
		t.Fatalf("simulator_tests = %+v", capabilities.SimulatorTests)
	}

	expectMCPRequestError(h, session, "preview_worker_start", map[string]any{"runtime": "opencode", "simulator_tests": true}, capabilities.SimulatorTests.Reason)
}

// list_models names the source of each list, lists Codex and OpenCode models,
// says Claude Code has no catalog and gives its default from the settings, and
// answers a second call from its cache. The CLI answers from the same source.
func TestListModelsNamesTheSourceOfEachRuntimeInEveryClient(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(`{"model":"sonnet-fixture"}`), 0600); err != nil {
		t.Fatal(err)
	}
	h := newOpenCodeFixture(t)
	// The shared service owns the cache the CLI reads; a private session has
	// its own service and cache.
	shared := connectMCP(h)

	first := mcpJSON[core.ModelCatalogReport](h, shared, "list_models", map[string]any{})
	second := mcpJSON[core.ModelCatalogReport](h, shared, "list_models", map[string]any{})

	byRuntime := func(report core.ModelCatalogReport, runtime core.Runtime) core.RuntimeModels {
		for _, entry := range report.Runtimes {
			if entry.Runtime == runtime {
				return entry
			}
		}
		t.Fatalf("no %s in %+v", runtime, report)
		return core.RuntimeModels{}
	}
	codex, openCode, claude := byRuntime(first, core.RuntimeCodex), byRuntime(first, core.RuntimeOpenCode), byRuntime(first, core.RuntimeClaudeCode)
	if !strings.Contains(codex.Source, "model/list") || !codex.Catalog || len(codex.Models) != 2 || codex.Models[0].Model != "fixture-model" ||
		!slices.Equal(codex.Models[0].Efforts, []string{"low"}) || codex.Cached {
		t.Errorf("codex = %+v", codex)
	}
	var names []string
	for _, model := range openCode.Models {
		names = append(names, model.Model)
	}
	if want := strings.Fields(fixtureOpenCodeModels); !strings.Contains(openCode.Source, "opencode models") || !slices.Equal(names, want) {
		t.Errorf("opencode = %+v, want models %v", openCode, want)
	}
	if claude.Catalog || len(claude.Models) != 0 || claude.DefaultModel != "sonnet-fixture" || !strings.Contains(claude.Note, "no catalog") {
		t.Errorf("claude code = %+v", claude)
	}

	if !byRuntime(second, core.RuntimeCodex).Cached || !byRuntime(second, core.RuntimeOpenCode).Cached {
		t.Errorf("the second list was not answered from the cache: %+v", second)
	}

	cli := cliJSON[core.RuntimeModels](h, "models", "--runtime", "codex", "--json")
	if cli.Source != codex.Source || len(cli.Models) != len(codex.Models) || !cli.Cached {
		t.Errorf("models --runtime codex = %+v, want the list the tool gave", cli)
	}
	text, stderr, err := cliOutput(h, "models", "--runtime", "claude-code")
	if err != nil || !strings.Contains(text, "Default model: sonnet-fixture") || !strings.Contains(text, "efforts not supported by this backend") {
		t.Errorf("models --runtime claude-code = %q, %v, %s", text, err, stderr)
	}
}

// A runtime that is not signed in or not installed is listed with the
// reason in both tools, and nothing is started for it.
func TestARuntimeThatIsNotSignedInIsListedWithTheReason(t *testing.T) {
	t.Setenv("BETTER_ORCHESTRATOR_NO_SIGNIN_CHECK", "")
	t.Setenv("BETTER_ORCHESTRATOR_CLAUDE", filepath.Join(t.TempDir(), "missing-claude"))
	h := newOpenCodeFixture(t)

	capabilities := cliJSON[core.RuntimeCapabilityReport](h, "capabilities")
	claude, _ := capabilityOf(t, capabilities, core.RuntimeClaudeCode, "writing")
	codex, _ := capabilityOf(t, capabilities, core.RuntimeCodex, "writing")
	if claude.SignedIn.State != core.SignInNo || !strings.Contains(claude.SignedIn.Reason, "not installed") ||
		claude.Version != "" || claude.VersionNote == "" || codex.SignedIn.State != core.SignInYes {
		t.Errorf("claude code = %+v, codex = %+v", claude, codex)
	}

	session := connectMCP(h)
	listed := mcpJSON[core.ModelCatalogReport](h, session, "list_models", map[string]any{"runtime": "claude-code"})
	if len(listed.Runtimes) != 1 || listed.Runtimes[0].Reason == "" || !strings.Contains(listed.Runtimes[0].Source, "not signed in") || len(listed.Runtimes[0].Models) != 0 {
		t.Errorf("list_models = %+v", listed)
	}
	if _, stderr, err := cliOutput(h, "models", "--runtime", "claude-code"); err == nil || !strings.Contains(stderr, listed.Runtimes[0].Reason) {
		t.Errorf("models --runtime claude-code: %v, %q; want the reason of the tool", err, stderr)
	}
}
