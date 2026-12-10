package opencode

import (
	"encoding/json"
	"maps"
	"regexp"
	"strconv"
	"strings"
)

// summaryProviders are the OpenCode providers that serve OpenAI GPT models
// over the Responses API, the only API in which OpenAI returns a reasoning
// summary. OpenCode 2.5.1 asks for that summary (reasoningSummary "auto") for
// a GitHub Copilot model only when an effort variant is selected; without one
// the model reasons silently. docs/opencode-reasoning-summary.md has the
// sources.
var summaryProviders = map[string]bool{"github-copilot": true, "openai": true}

// reasoningGPT matches the GPT models that reason: GPT-5 and later, and the
// o-series. The API rejects a reasoning summary for a model that does not
// reason.
var reasoningGPT = regexp.MustCompile(`^(?:gpt-(\d+)|o\d)`)

func reasoningModel(provider, id string) bool {
	// OpenCode routes GPT-5 mini on GitHub Copilot to Chat Completions when
	// Copilot's model list does not say otherwise; there the API returns no
	// summary and nothing is set. OpenAI serves it over Responses.
	if provider == "github-copilot" && id == "gpt-5-mini" {
		return false
	}

	match := reasoningGPT.FindStringSubmatch(id)
	if match == nil {
		return false
	}
	if match[1] != "" {
		if version, _ := strconv.Atoi(match[1]); version < 5 {
			return false
		}
	}

	// The chat aliases answer without reasoning.
	return !strings.Contains(id, "-chat")
}

// withReasoningSummary returns the provider definitions with
// reasoningSummary "auto" in the settings of the selected model, so that a
// GPT model shows its reasoning summary as agent thoughts. A reasoningSummary
// of the user, on the provider or on the model, stays as it is. The
// definitions passed in are not changed.
func withReasoningSummary(
	definitions map[string]map[string]json.RawMessage, selection modelSelection,
) map[string]map[string]json.RawMessage {
	provider := selection.ProviderID
	current := definitions[provider]
	canonical := provider
	if name := stringSetting(current["canonical"]); name != "" {
		canonical = name
	}
	if !summaryProviders[canonical] || selection.Model == "" {
		return definitions
	}

	var models map[string]map[string]json.RawMessage
	_ = json.Unmarshal(current["models"], &models)
	model := models[selection.Model]
	target := selection.Model
	if name := stringSetting(model["modelID"]); name != "" {
		target = name
	}
	if !reasoningModel(canonical, target) || hasReasoningSummary(current["settings"]) || hasReasoningSummary(model["settings"]) {
		return definitions
	}

	settings := cloneObject(model["settings"])
	settings["reasoningSummary"] = json.RawMessage(`"auto"`)

	return withModelSettings(definitions, selection, settings)
}

// withModelSettings returns the definitions with the settings of the selected
// model replaced, cloning every level it changes.
func withModelSettings(
	definitions map[string]map[string]json.RawMessage, selection modelSelection, settings map[string]json.RawMessage,
) map[string]map[string]json.RawMessage {
	provider := selection.ProviderID
	var models map[string]map[string]json.RawMessage
	_ = json.Unmarshal(definitions[provider]["models"], &models)
	if models == nil {
		models = make(map[string]map[string]json.RawMessage)
	}

	model := maps.Clone(models[selection.Model])
	if model == nil {
		model = make(map[string]json.RawMessage)
	}
	model["settings"], _ = json.Marshal(settings)
	models[selection.Model] = model

	scopedProvider := make(map[string]json.RawMessage)
	maps.Copy(scopedProvider, definitions[provider])
	scopedProvider["models"], _ = json.Marshal(models)

	result := make(map[string]map[string]json.RawMessage)
	maps.Copy(result, definitions)
	result[provider] = scopedProvider

	return result
}

func cloneObject(raw json.RawMessage) map[string]json.RawMessage {
	var object map[string]json.RawMessage
	_ = json.Unmarshal(raw, &object)
	if object == nil {
		object = make(map[string]json.RawMessage)
	}

	return object
}

func hasReasoningSummary(settings json.RawMessage) bool {
	var values map[string]json.RawMessage
	_ = json.Unmarshal(settings, &values)
	_, found := values["reasoningSummary"]

	return found
}
