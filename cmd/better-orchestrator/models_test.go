package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/opencode"
)

type fakeCatalog struct {
	listed   []string
	provider string
	checked  string
	info     opencode.ModelInfo
	err      error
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
		{"--runtime", "codex"},
		{"--nonsense"},
	} {
		catalog := &fakeCatalog{}
		if out, err := runModelsCommand(t, catalog, args...); err == nil || out != "" || catalog.checked != "" || catalog.listed != nil {
			t.Errorf("%v: output %q, error %v", args, out, err)
		}
	}
}
