package opencode

import (
	"encoding/json"
	"strings"
)

type workerEnvironmentScope struct {
	sdkProvider       string
	key               string
	storedMethod      string
	hasBedrockProfile bool
}

func sdkEnvironmentProvider(provider string, definitions map[string]map[string]json.RawMessage) string {
	for remaining := len(definitions); remaining >= 0 && provider != ""; remaining-- {
		switch provider {
		case "amazon-bedrock", "google-vertex", "azure":
			return provider
		}

		provider = stringSetting(definitions[provider]["canonical"])
	}

	return ""
}

func hasConfiguredBedrockProfile(definitions map[string]map[string]json.RawMessage, selection modelSelection) bool {
	for _, id := range []string{selection.ProviderID, "amazon-bedrock"} {
		var settings struct{ Profile string }
		_ = json.Unmarshal(definitions[id]["settings"], &settings)
		if settings.Profile != "" {
			return true
		}
	}

	var models map[string]struct{ Settings struct{ Profile string } }
	_ = json.Unmarshal(definitions[selection.ProviderID]["models"], &models)

	return models[selection.Model].Settings.Profile != ""
}

func (scope workerEnvironmentScope) sdkEnvironment(environment []string) []string {
	useSDKCredentials := scope.key == "" && (scope.storedMethod == "" || scope.storedMethod == "external")
	switch scope.sdkProvider {
	case "amazon-bedrock":
		names := []string{"AWS_REGION", "AWS_DEFAULT_REGION"}
		if useSDKCredentials {
			names = append(names, scope.bedrockCredentials(environment)...)
		}

		return names
	case "google-vertex":
		names := []string{"GOOGLE_VERTEX_PROJECT", "GOOGLE_CLOUD_PROJECT", "GCP_PROJECT", "GCLOUD_PROJECT",
			"GOOGLE_VERTEX_LOCATION", "GOOGLE_CLOUD_LOCATION", "VERTEX_LOCATION"}
		if useSDKCredentials {
			names = append(names, "GOOGLE_APPLICATION_CREDENTIALS", "CLOUDSDK_CONFIG")
		}

		return names
	case "azure":
		names := []string{"AZURE_RESOURCE_NAME", "AZURE_COGNITIVE_SERVICES_RESOURCE_NAME"}
		if useSDKCredentials {
			names = append(names, "AZURE_CONFIG_DIR")
		}

		return names
	default:
		return nil
	}
}

func (scope workerEnvironmentScope) bedrockCredentials(environment []string) []string {
	configFiles := []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"}

	// A saved external credential already selects its profile. The AWS
	// JavaScript SDK honors an ambient named profile before environment keys.
	switch {
	case scope.storedMethod == "external" || scope.hasBedrockProfile:
		return configFiles
	case workerEnvironmentHas(environment, "AWS_PROFILE"):
		return append(configFiles, "AWS_PROFILE")
	case workerEnvironmentHas(environment, "AWS_ACCESS_KEY_ID") && workerEnvironmentHas(environment, "AWS_SECRET_ACCESS_KEY"):
		return []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}
	case workerEnvironmentHas(environment, "AWS_WEB_IDENTITY_TOKEN_FILE"):
		return []string{"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_ROLE_SESSION_NAME"}
	case workerEnvironmentHas(environment, "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") ||
		workerEnvironmentHas(environment, "AWS_CONTAINER_CREDENTIALS_FULL_URI"):
		return []string{"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
			"AWS_CONTAINER_AUTHORIZATION_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"}
	default:
		return configFiles
	}
}

func workerEnvironmentHas(environment []string, name string) bool {
	for _, entry := range environment {
		key, value, _ := strings.Cut(entry, "=")
		if key == name && value != "" {
			return true
		}
	}

	return false
}
