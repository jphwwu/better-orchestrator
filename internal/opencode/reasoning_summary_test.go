package opencode

import (
	"encoding/json"
	"testing"
)

func summaryOf(t *testing.T, definitions map[string]map[string]json.RawMessage, provider, model string) string {
	t.Helper()

	var models map[string]struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	_ = json.Unmarshal(definitions[provider]["models"], &models)

	return stringSetting(models[model].Settings["reasoningSummary"])
}

func TestWriterAsksCopilotGPTForReasoningSummary(t *testing.T) {
	for _, model := range []string{"gpt-5.5", "gpt-5.2-codex", "gpt-6", "o3"} {
		scoped := withReasoningSummary(nil, modelSelection{ProviderID: "github-copilot", Model: model})
		if got := summaryOf(t, scoped, "github-copilot", model); got != "auto" {
			t.Errorf("%s: reasoningSummary = %q, want auto", model, got)
		}
	}
}

func TestWriterAsksOpenAIGPTForReasoningSummary(t *testing.T) {
	scoped := withReasoningSummary(nil, modelSelection{ProviderID: "openai", Model: "gpt-5.5"})
	if got := summaryOf(t, scoped, "openai", "gpt-5.5"); got != "auto" {
		t.Fatalf("reasoningSummary = %q, want auto", got)
	}
}

func TestWriterLeavesOtherModelsAlone(t *testing.T) {
	for _, selection := range []modelSelection{
		{ProviderID: "github-copilot", Model: "claude-sonnet-5"},
		{ProviderID: "github-copilot", Model: "gpt-4.1"},
		{ProviderID: "github-copilot", Model: "gpt-5-chat-latest"},
		{ProviderID: "github-copilot", Model: "gemini-3-pro"},
		{ProviderID: "github-copilot"},
		{ProviderID: "anthropic", Model: "gpt-5.5"},
	} {
		scoped := withReasoningSummary(nil, selection)
		if len(scoped) != 0 {
			t.Errorf("%+v: got definitions %v, want none", selection, scoped)
		}
	}
}

func TestWriterKeepsAUsersReasoningSummary(t *testing.T) {
	for name, raw := range map[string]string{
		"model":    `{"models":{"gpt-5.5":{"settings":{"reasoningSummary":"detailed"}}}}`,
		"provider": `{"settings":{"reasoningSummary":"detailed"},"models":{"gpt-5.5":{}}}`,
	} {
		var definition map[string]json.RawMessage
		_ = json.Unmarshal([]byte(raw), &definition)
		definitions := map[string]map[string]json.RawMessage{"github-copilot": definition}

		scoped := withReasoningSummary(definitions, modelSelection{ProviderID: "github-copilot", Model: "gpt-5.5"})

		var settings map[string]json.RawMessage
		if name == "model" {
			settings = nil
			if got := summaryOf(t, scoped, "github-copilot", "gpt-5.5"); got != "detailed" {
				t.Errorf("%s: model reasoningSummary = %q, want detailed", name, got)
			}
		} else {
			_ = json.Unmarshal(scoped["github-copilot"]["settings"], &settings)
			if stringSetting(settings["reasoningSummary"]) != "detailed" {
				t.Errorf("%s: provider reasoningSummary changed", name)
			}
			if got := summaryOf(t, scoped, "github-copilot", "gpt-5.5"); got != "" {
				t.Errorf("%s: model got reasoningSummary %q next to the user's provider setting", name, got)
			}
		}
	}
}

func TestWriterKeepsTheOtherSettingsAndDoesNotChangeItsInput(t *testing.T) {
	var definition map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"name":"Copilot","models":{"gpt-5.5":{"settings":{"reasoningEffort":"low"},"name":"G"},"other":{}}}`), &definition)
	definitions := map[string]map[string]json.RawMessage{"github-copilot": definition}
	before := string(definition["models"])

	scoped := withReasoningSummary(definitions, modelSelection{ProviderID: "github-copilot", Model: "gpt-5.5"})

	if string(definition["models"]) != before {
		t.Fatalf("input changed: %s", definition["models"])
	}
	if stringSetting(scoped["github-copilot"]["name"]) != "Copilot" {
		t.Errorf("provider name lost: %v", scoped["github-copilot"])
	}
	var models map[string]struct {
		Name     string
		Settings map[string]string
	}
	_ = json.Unmarshal(scoped["github-copilot"]["models"], &models)
	if models["gpt-5.5"].Settings["reasoningEffort"] != "low" || models["gpt-5.5"].Name != "G" {
		t.Errorf("model settings lost: %+v", models["gpt-5.5"])
	}
	if _, found := models["other"]; !found {
		t.Errorf("other model lost: %+v", models)
	}
}

func TestWriterResolvesAnAliasAndACanonicalProvider(t *testing.T) {
	var definition map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"canonical":"github-copilot","models":{"fast":{"modelID":"gpt-5.5"}}}`), &definition)
	definitions := map[string]map[string]json.RawMessage{"work": definition}

	scoped := withReasoningSummary(definitions, modelSelection{ProviderID: "work", Model: "fast"})

	if got := summaryOf(t, scoped, "work", "fast"); got != "auto" {
		t.Fatalf("reasoningSummary = %q, want auto", got)
	}
}

func TestScopedWritingConfigCarriesTheReasoningSummary(t *testing.T) {
	selection := modelSelection{ProviderID: "github-copilot", Model: "gpt-5.5"}

	config, err := scopedWritingConfig(WorkerPolicy{Checkout: "/w"}, nil, selection, nil)
	if err != nil {
		t.Fatal(err)
	}

	var decoded struct {
		Providers map[string]map[string]json.RawMessage `json:"providers"`
	}
	if err := json.Unmarshal([]byte(config), &decoded); err != nil {
		t.Fatal(err)
	}
	if got := summaryOf(t, decoded.Providers, "github-copilot", "gpt-5.5"); got != "auto" {
		t.Fatalf("reasoningSummary in the worker config = %q, want auto", got)
	}
}
