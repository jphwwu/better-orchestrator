package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/opencode"
)

type fakeCatalog struct {
	listed   []string
	provider string
	checked  string
	info     opencode.ModelInfo
	err      error

	// service is what the shared service lists; asked is the runtime it was
	// asked about.
	service core.RuntimeModels
	asked   string
}

func (c *fakeCatalog) Listed(_ context.Context, runtime string) (core.RuntimeModels, error) {
	c.asked = runtime
	return c.service, c.err
}

func (c *fakeCatalog) List(_ context.Context, provider string) ([]string, error) {
	c.provider = provider
	return c.listed, c.err
}

func (c *fakeCatalog) Check(_ context.Context, model string) (opencode.ModelInfo, error) {
	c.checked = model
	return c.info, c.err
}

func runModelsCommand(t *testing.T, catalog *fakeCatalog, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runModels(t.Context(), args, &out, catalog)
	return out.String(), err
}

func TestModelsListsOneModelPerLine(t *testing.T) {
	catalog := &fakeCatalog{listed: []string{"github-copilot/a", "github-copilot/b"}}

	out, err := runModelsCommand(t, catalog, "--runtime", "opencode", "--provider", "github-copilot")

	if err != nil || out != "github-copilot/a\ngithub-copilot/b\n" || catalog.provider != "github-copilot" {
		t.Fatalf("output = %q, provider %q, error %v", out, catalog.provider, err)
	}
}

func TestModelsListPrintsJSONForScripts(t *testing.T) {
	catalog := &fakeCatalog{listed: []string{"openai/a"}}

	out, err := runModelsCommand(t, catalog, "--runtime", "opencode", "--json")

	var parsed struct {
		Runtime  string
		Provider string
		Models   []string
	}
	if err != nil || json.Unmarshal([]byte(out), &parsed) != nil ||
		parsed.Runtime != "opencode" || parsed.Provider != "" || !slices.Equal(parsed.Models, []string{"openai/a"}) {
		t.Fatalf("output = %q, error %v", out, err)
	}
}

func TestModelsCheckPrintsTheEffortVariants(t *testing.T) {
	catalog := &fakeCatalog{info: opencode.ModelInfo{
		Model: "github-copilot/a", Efforts: []string{"low", "high"}, DefaultEffort: "low",
	}}

	out, err := runModelsCommand(t, catalog, "--runtime", "opencode", "--check", "github-copilot/a")

	for _, want := range []string{"OpenCode accepted model github-copilot/a", "Effort variants: low, high", "Default effort: low"} {
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("output = %q, error %v, want %q", out, err, want)
		}
	}
	if catalog.checked != "github-copilot/a" {
		t.Fatalf("checked %q", catalog.checked)
	}

	catalog.info = opencode.ModelInfo{Model: "local/plain"}
	out, err = runModelsCommand(t, catalog, "--runtime", "opencode", "--check", "local/plain")
	if err != nil || !strings.Contains(out, "Effort variants: none") || strings.Contains(out, "Default effort") {
		t.Fatalf("output for a model without variants = %q, error %v", out, err)
	}
}

func TestModelsCheckJSONListsEmptyVariantsAsAnArray(t *testing.T) {
	catalog := &fakeCatalog{info: opencode.ModelInfo{Model: "local/plain"}}

	out, err := runModelsCommand(t, catalog, "--runtime", "opencode", "--check", "local/plain", "--json")

	if err != nil || !strings.Contains(out, `"efforts":[]`) || !strings.Contains(out, `"model":"local/plain"`) ||
		!strings.Contains(out, `"runtime":"opencode"`) {
		t.Fatalf("output = %q, error %v", out, err)
	}
}

func TestModelsCheckReportsARejectionAsAnError(t *testing.T) {
	catalog := &fakeCatalog{err: errors.New(`OpenCode rejected the model "local/unknown" over ACP: Model not found`)}

	out, err := runModelsCommand(t, catalog, "--runtime", "opencode", "--check", "local/unknown")

	if err == nil || !strings.Contains(err.Error(), "Model not found") || out != "" {
		t.Fatalf("output = %q, error %v", out, err)
	}
}

func TestModelsRejectsUnusableArguments(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"--provider", "openai"},
		{"--runtime", "opencode", "extra"},
		{"--runtime", "opencode", "--check", "a/b", "--provider", "a"},
		{"--runtime", "gemini"},
		{"--runtime", "copilot", "--provider", "github-copilot"},
		{"--runtime", "codex", "--check", "gpt-x"},
		{"--runtime", "claude-code", "--provider", "anthropic"},
		{"--nonsense"},
	} {
		catalog := &fakeCatalog{}
		if out, err := runModelsCommand(t, catalog, args...); err == nil || out != "" || catalog.checked != "" || catalog.listed != nil || catalog.asked != "" {
			t.Errorf("%v: output %q, error %v", args, out, err)
		}
	}
}

// The shared service also supplies the catalog for the MCP tool list_models.
func TestModelsListsCodexModelsFromTheServiceWithTheirSource(t *testing.T) {
	catalog := &fakeCatalog{service: core.RuntimeModels{
		Runtime: core.RuntimeCodex, Source: "codex app-server, method model/list", Catalog: true,
		Models: []core.CatalogModel{{Model: "gpt-x", Default: true, DefaultEffort: "medium", Efforts: []string{"low", "medium"}}, {Model: "gpt-y"}},
	}}

	out, err := runModelsCommand(t, catalog, "--runtime", "codex")

	want := "Source: codex app-server, method model/list\ngpt-x (default; default effort medium; efforts low, medium)\ngpt-y\n"
	if err != nil || out != want || catalog.asked != "codex" || catalog.checked != "" || catalog.listed != nil {
		t.Fatalf("output = %q, asked %q, error %v", out, catalog.asked, err)
	}

	asJSON, err := runModelsCommand(t, catalog, "--runtime", "codex", "--json")
	if err != nil || !strings.Contains(asJSON, `"source":"codex app-server, method model/list"`) || !strings.Contains(asJSON, `"model":"gpt-x"`) {
		t.Fatalf("JSON output = %q, error %v", asJSON, err)
	}
}

func TestModelsListsCopilotModelsFromTheService(t *testing.T) {
	catalog := &fakeCatalog{service: core.RuntimeModels{
		Runtime: core.RuntimeCopilot,
		Source:  "copilot --acp",
		Catalog: true,
		Models:  []core.CatalogModel{{Model: "gpt-6.2-sol"}},
	}}

	out, err := runModelsCommand(t, catalog, "--runtime", "copilot")
	if err != nil || out != "Source: copilot --acp\ngpt-6.2-sol\n" || catalog.asked != "copilot" {
		t.Fatalf("output = %q, runtime = %q, error = %v", out, catalog.asked, err)
	}

	out, err = runModelsCommand(t, catalog, "--runtime", "copilot", "--json")
	var got core.RuntimeModels
	if err != nil || json.Unmarshal([]byte(out), &got) != nil ||
		got.Runtime != core.RuntimeCopilot || got.Source != catalog.service.Source ||
		len(got.Models) != 1 || got.Models[0].Model != "gpt-6.2-sol" {
		t.Fatalf("JSON output = %q, error = %v", out, err)
	}
}

func TestModelsSaysClaudeCodeHasNoCatalog(t *testing.T) {
	catalog := &fakeCatalog{service: core.RuntimeModels{
		Runtime: core.RuntimeClaudeCode, Source: "none: Claude Code has no model catalog", DefaultModel: "opus",
		Note: "no catalog: accepts the aliases and model IDs Claude Code accepts; default from settings; efforts not supported by this backend",
	}}

	out, err := runModelsCommand(t, catalog, "--runtime", "claude-code")

	for _, want := range []string{"Default model: opus", "no catalog: accepts the aliases and model IDs Claude Code accepts"} {
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("output = %q, error %v, want %q", out, err, want)
		}
	}
}

// A runtime that is not signed in, or does not answer, is a failed command
// that carries the reason.
func TestModelsReportsAUnavailableCatalogAsAnError(t *testing.T) {
	for _, service := range []core.RuntimeModels{
		{Runtime: core.RuntimeCodex, Source: "none: Codex is not signed in", Reason: "Codex is not signed in; sign in with: codex login"},
		{Runtime: core.RuntimeCodex, Source: "codex app-server", Catalog: true, Reason: "Codex did not answer within 20s"},
	} {
		out, err := runModelsCommand(t, &fakeCatalog{service: service}, "--runtime", "codex")
		if err == nil || !strings.Contains(err.Error(), service.Reason) || out != "" {
			t.Errorf("%s: output %q, error %v", service.Reason, out, err)
		}
	}

	if _, err := runModelsCommand(t, &fakeCatalog{err: errors.New("update the service")}, "--runtime", "codex"); err == nil || err.Error() != "update the service" {
		t.Errorf("an error of the service = %v", err)
	}
}
