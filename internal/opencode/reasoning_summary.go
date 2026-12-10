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

func reasoningModel(id string) bool {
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
	if !reasoningModel(target) || hasReasoningSummary(current["settings"]) || hasReasoningSummary(model["settings"]) {
		return definitions
	}

	var settings map[string]json.RawMessage
	_ = json.Unmarshal(model["settings"], &settings)
	if settings == nil {
		settings = make(map[string]json.RawMessage)
	}
	settings["reasoningSummary"] = json.RawMessage(`"auto"`)

	scopedModel := maps.Clone(model)
	if scopedModel == nil {
		scopedModel = make(map[string]json.RawMessage)
	}
	scopedModel["settings"], _ = json.Marshal(settings)

	scopedModels := maps.Clone(models)
	if scopedModels == nil {
		scopedModels = make(map[string]map[string]json.RawMessage)
	}
	scopedModels[selection.Model] = scopedModel

	scopedProvider := maps.Clone(current)
	if scopedProvider == nil {
		scopedProvider = make(map[string]json.RawMessage)
	}
	scopedProvider["models"], _ = json.Marshal(scopedModels)

	result := maps.Clone(definitions)
	if result == nil {
		result = make(map[string]map[string]json.RawMessage)
	}
	result[provider] = scopedProvider

	return result
}

func hasReasoningSummary(settings json.RawMessage) bool {
	var values map[string]json.RawMessage
	_ = json.Unmarshal(settings, &values)
	_, found := values["reasoningSummary"]

	return found
}
