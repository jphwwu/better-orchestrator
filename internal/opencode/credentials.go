package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

const writingModelRequired = "choose an OpenCode provider/model explicitly or set the default model in OpenCode before starting a writing worker"

type openCodeConfigSource struct {
	Type string
	Path string
	Info map[string]json.RawMessage
}

type modelSelection struct {
	ProviderID string `json:"providerID"`
	Model      string `json:"model"`
	Variant    string `json:"variant,omitempty"`
}

type providerConnections struct {
	ID          string
	Connections []authConnection
}

// InMemoryDatabaseEnv is the environment entry that gives an OpenCode probe an
// empty in-memory database, so it never writes OpenCode's own.
const InMemoryDatabaseEnv = "OPENCODE_DB=:memory:"

func restrictWritingCredentials(
	ctx context.Context, process *exec.Cmd, policy WorkerPolicy, model, effort string, login loginFiles, credentials *[]string,
) (string, string, error) {
	// Let OpenCode parse JSONC and resolve its configuration sources with the
	// original environment, using an empty database and no project plugins.
	probe := &exec.Cmd{
		Path: process.Path, Args: process.Args, Dir: process.Dir,
		Env: append(slices.Clone(process.Env), InMemoryDatabaseEnv),
	}
	var sources []openCodeConfigSource
	if !readMetadata(ctx, probe, &sources, "debug", "config") {
		return "", "", errors.New("could not resolve OpenCode's writing worker configuration")
	}

	var connections []providerConnections
	if !readMetadata(ctx, probe, &connections, "auth", "list", "--format", "json") {
		return "", "", errors.New("could not identify OpenCode provider environment connections")
	}

	var legacy map[string]json.RawMessage
	if login.database == "" {
		var err error
		legacy, err = legacyCredentials(login.legacy)
		if err != nil {
			return "", "", err
		}
	}

	selection, err := writingModel(ctx, model, sources, connections, login.database, legacy)
	if err != nil {
		return "", "", err
	}
	// An explicitly requested effort overrides the configured variant; ACP
	// verifies it against the selected model before the first prompt.
	if effort != "" {
		selection.Variant = effort
	}

	provider := selection.ProviderID
	definitions := configuredProviders(sources, selection)
	if model != "" {
		// An explicit choice must belong to a provider this profile can use.
		known, err := knownProviders(ctx, sources, connections, login.database, legacy)
		if err != nil {
			return "", "", err
		}
		if err := checkProviderCoverage(provider, known, sdkEnvironmentProvider(provider, definitions) != ""); err != nil {
			return "", "", err
		}
	}
	integration := providerIntegration(provider)
	var stored selectedCredential
	var legacyEntry json.RawMessage
	if login.database != "" {
		stored, err = nativeCredential(ctx, login.database, integration)
	} else {
		legacyEntry, err = selectedLegacyCredential(legacy, integration)
	}
	if err != nil {
		return "", "", err
	}

	config, err := scopedWritingConfig(policy, sources, selection, definitions)
	if err != nil {
		return "", "", err
	}

	process.Args[2] += protectConfigSources(sources)
	database := filepath.Join(process.Dir, "data", "opencode", "opencode.db")
	scope := workerEnvironmentScope{sdkProvider: sdkEnvironmentProvider(provider, definitions)}
	if scope.sdkProvider == "amazon-bedrock" {
		scope.hasBedrockProfile = hasConfiguredBedrockProfile(definitions, selection)
	}
	switch {
	case stored.ID != "":
		var storedValue struct{ Type string }
		_ = json.Unmarshal(stored.Value, &storedValue)
		scope.storedMethod = storedValue.Type
		if scope.storedMethod == "" {
			scope.storedMethod = "stored"
		}
	case legacyEntry != nil:
		scope.storedMethod = "legacy"
	default:
		scope.key = integrationEnvironment(connections, integration)
		if scope.sdkProvider == "" {
			stored = environmentCredential(process, integration, scope.key)
		}
	}
	// Import removes the selected key from the process environment.
	// Keep it in memory only for masking the runtime's output.
	*credentials = append(redact.Configuration(stored.Value), redact.Configuration(legacyEntry)...)
	process.Env = scopedWorkerEnvironment(process, config, database, scope)

	if err := useDeveloperGit(ctx, process, policy.Checkout); err != nil {
		return "", "", err
	}

	if err := installCredential(ctx, process, database, integration, stored, legacyEntry); err != nil {
		return "", "", err
	}

	if selection.Model != "" {
		model = provider + "/" + selection.Model
	}

	return model, provider, nil
}

// useDeveloperGit avoids the xcrun cache refresh in the system git shim.
func useDeveloperGit(ctx context.Context, process *exec.Cmd, checkout string) error {
	git, err := exec.LookPath("git")
	if err != nil || git != "/usr/bin/git" {
		return nil
	}
	output, err := exec.CommandContext(ctx, "/usr/bin/xcode-select", "--print-path").Output()
	if err != nil {
		return errors.New("locate the selected developer tools for Git")
	}
	bin, err := filepath.EvalSymlinks(filepath.Join(strings.TrimSpace(string(output)), "usr", "bin"))
	if err != nil || !filepath.IsAbs(bin) || strings.ContainsRune(bin, os.PathListSeparator) || isWithin(checkout, bin) || isWithin(process.Dir, bin) {
		return errors.New("put the developer tools outside the worker's writable directories")
	}
	dirs := filepath.SplitList(os.Getenv("PATH"))
	if index := slices.Index(dirs, "/usr/bin"); index >= 0 {
		dirs = slices.Insert(dirs, index, bin)
		process.Env = append(process.Env, "PATH="+strings.Join(dirs, string(os.PathListSeparator)))
	}
	return nil
}

func writingModel(
	ctx context.Context, model string, sources []openCodeConfigSource, connections []providerConnections,
	database string, legacy map[string]json.RawMessage,
) (modelSelection, error) {
	if model != "" {
		provider, id, ok := strings.Cut(model, "/")
		if !ok || !validCredentialProvider(provider) || id == "" {
			return modelSelection{}, errors.New(writingModelRequired)
		}

		return modelSelection{ProviderID: provider, Model: id}, nil
	}

	for index := len(sources) - 1; index >= 0; index-- {
		raw, found := sources[index].Info["model"]
		if !found {
			continue
		}

		var selection modelSelection
		if json.Unmarshal(raw, &selection) != nil || !validCredentialProvider(selection.ProviderID) || selection.Model == "" {
			return modelSelection{}, errors.New(writingModelRequired)
		}

		return selection, nil
	}

	// An implicit start is safe when only one provider has local access.
	// Do not guess when OpenCode would have to choose between accounts.
	providers, err := knownProviders(ctx, sources, connections, database, legacy)
	if err != nil {
		return modelSelection{}, err
	}

	if len(providers) == 0 {
		// OpenCode offers public models for signed-out users.
		return modelSelection{ProviderID: "opencode"}, nil
	}

	if len(providers) == 1 {
		for provider := range providers {
			if validCredentialProvider(provider) {
				return modelSelection{ProviderID: provider}, nil
			}
		}
	}

	return modelSelection{}, errors.New(writingModelRequired)
}

func validCredentialProvider(provider string) bool {
	return provider != "" && !strings.ContainsAny(provider, "/#*?\\\r\n")
}

func configuredProviders(sources []openCodeConfigSource, selected modelSelection) map[string]map[string]json.RawMessage {
	definitions := make(map[string]map[string]json.RawMessage)
	for _, source := range sources {
		for id, provider := range providerDefinitions(source) {
			definitions[id] = mergeConfig(definitions[id], provider)
		}
	}

	scoped := make(map[string]map[string]json.RawMessage)
	model := selected.Model
	for id := selected.ProviderID; id != ""; {
		if scoped[id] != nil || definitions[id] == nil {
			break
		}

		definition := definitions[id]
		if model != "" {
			var models map[string]map[string]json.RawMessage
			_ = json.Unmarshal(definition["models"], &models)
			delete(definition, "models")
			if current := models[model]; current != nil {
				definition["models"], _ = json.Marshal(map[string]map[string]json.RawMessage{model: current})
				if target := stringSetting(current["modelID"]); target != "" {
					model = target
				}
			}
		}

		scoped[id] = definition
		id = stringSetting(definition["canonical"])
	}

	return scoped
}

func providerDefinitions(source openCodeConfigSource) map[string]map[string]json.RawMessage {
	var providers map[string]map[string]json.RawMessage
	_ = json.Unmarshal(source.Info["providers"], &providers)

	return providers
}

func providerIntegration(provider string) string {
	if provider == "opencode-go" {
		return "opencode"
	}

	return provider
}

func stringSetting(value json.RawMessage) string {
	var result string
	_ = json.Unmarshal(value, &result)

	return result
}

func mergeConfig(base, override map[string]json.RawMessage) map[string]json.RawMessage {
	if base == nil {
		base = make(map[string]json.RawMessage)
	}

	for key, value := range override {
		var child, next map[string]json.RawMessage
		if json.Unmarshal(base[key], &child) == nil && child != nil && json.Unmarshal(value, &next) == nil && next != nil {
			value, _ = json.Marshal(mergeConfig(child, next))
		}

		base[key] = value
	}

	return base
}

func scopedWritingConfig(
	policy WorkerPolicy, sources []openCodeConfigSource, selection modelSelection, definitions map[string]map[string]json.RawMessage,
) (string, error) {
	config := make(map[string]json.RawMessage)
	for _, source := range sources {
		// These settings shape the worker's model catalog.
		for _, key := range []string{"experimental", "small_model", "default_variant"} {
			if value, ok := source.Info[key]; ok {
				config[key] = value
			}
		}
	}

	// Do not change definitions itself: the caller still derives the worker's
	// environment from it.
	if scoped := withReasoningSummary(definitions, selection); len(scoped) != 0 {
		config["providers"], _ = json.Marshal(scoped)
	}
	if selection.Model != "" {
		config["model"], _ = json.Marshal(selection)
	}

	writerConfig := applyWorkerConfig(policy, config)
	var workerPolicies []restriction
	_ = json.Unmarshal(writerConfig["policies"], &workerPolicies)

	policies, err := scopedProviderPolicies(sources, selection.ProviderID)
	if err != nil {
		return "", err
	}

	writerConfig["policies"], _ = json.Marshal(append(policies, workerPolicies...))
	encoded, err := json.Marshal(writerConfig)

	return string(encoded), err
}

func scopedProviderPolicies(sources []openCodeConfigSource, provider string) ([]restriction, error) {
	// OpenCode applies the first source's policies last. Within each source
	// the last matching policy wins. Keep the chosen provider subject to
	// those rules before replacing provider.use with the narrower rule.
	policies := []restriction{
		{"provider.use", "*", "deny"},
		{"provider.use", provider, "allow"},
	}
	var decision string
	for index := len(sources) - 1; index >= 0; index-- {
		var rules []restriction
		_ = json.Unmarshal(sources[index].Info["policies"], &rules)
		for _, rule := range rules {
			if rule.Action != "provider.use" {
				policies = append(policies, rule)
				continue
			}

			if matchProviderPolicy(provider, rule.Resource) {
				decision = rule.Effect
			}
		}
	}

	if decision == "deny" {
		return nil, errors.New("OpenCode configuration policy denies the writing worker's selected provider")
	}

	return policies, nil
}

func matchProviderPolicy(provider, pattern string) bool {
	regex := regexp.QuoteMeta(strings.ReplaceAll(pattern, "\\", "/"))
	regex = strings.NewReplacer(`\*`, ".*", `\?`, ".").Replace(regex)
	if prefix, found := strings.CutSuffix(regex, " .*"); found {
		regex = prefix + "( .*)?"
	}

	matched, _ := regexp.MatchString("(?s)^"+regex+"$", strings.ReplaceAll(provider, "\\", "/"))
	return matched
}

func protectConfigSources(sources []openCodeConfigSource) string {
	var profile strings.Builder
	for _, source := range sources {
		if source.Type != "document" || source.Path == "" {
			continue
		}

		resolved, err := filepath.EvalSymlinks(source.Path)
		if err == nil {
			profile.WriteString("(deny file-read-data (literal " + strconv.Quote(resolved) + "))\n")
		}
	}

	return profile.String()
}

// Plain API keys use the same stdin import as saved accounts. Cloud SDK
// credential chains keep their provider-specific environment.
func environmentCredential(process *exec.Cmd, integration, variable string) selectedCredential {
	if variable == "" || !safeProviderEnvironment(variable) {
		return selectedCredential{}
	}

	for _, entry := range process.Environ() {
		name, key, _ := strings.Cut(entry, "=")
		if name == variable && key != "" {
			value, _ := json.Marshal(map[string]string{"type": "key", "key": key})
			return selectedCredential{
				ID: "worker-environment", IntegrationID: integration,
				Label: "Worker", Active: true, Value: value,
			}
		}
	}

	return selectedCredential{}
}

func integrationEnvironment(connections []providerConnections, integration string) string {
	for _, entry := range connections {
		if entry.ID != integration {
			continue
		}

		for _, connection := range entry.Connections {
			if connection.Type == "env" {
				return connection.Name
			}
		}
	}

	return ""
}

func scopedWorkerEnvironment(process *exec.Cmd, config, database string, scope workerEnvironmentScope) []string {
	inherited := process.Environ()
	sdkFields := scope.sdkEnvironment(inherited)

	var environment []string
	for _, entry := range inherited {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "TERM", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
			"OPENCODE_CONFIG_PROJECT_DISABLE", "OPENCODE_DISABLE_PROJECT_CONFIG", "OPENCODE_DISABLE_CLAUDE_CODE",
			"OPENCODE_DISABLE_EXTERNAL_SKILLS", "OPENCODE_DISABLE_AUTOUPDATE", "OPENCODE_DISABLE_LSP_DOWNLOAD",
			"OPENCODE_DISABLE_FILEWATCHER", "OPENCODE_DISABLE_FFF", "OPENCODE_PRINT_LOGS", "OPENCODE_DISABLE_MODELS_FETCH":
			environment = append(environment, entry)
		default:
			// The base includes proxy settings, which route provider and web
			// fetch traffic as for the user's own OpenCode; webfetch deny
			// rules match the target URL, so they apply through a proxy too.
			if sandbox.BaseVariable(key) || sandbox.ToolchainVariable(key) || slices.Contains(sdkFields, key) || (scope.sdkProvider != "" && key == scope.key && safeProviderEnvironment(key)) {
				environment = append(environment, entry)
			}
		}
	}

	environment = append(environment, sandbox.ScopedGitEnvironment()...)
	environment = append(environment, sandbox.CacheEnvironment(process.Dir)...)
	return append(environment,
		"OPENCODE_CONFIG_DIR="+filepath.Join(process.Dir, "config"),
		"OPENCODE_CONFIG_CONTENT="+config,
		"OPENCODE_DB="+database,
		// The writer keeps none of the user's other flags, as before.
		"OPENCODE_FLAGS="+withoutEnvSecretsFlag(""),
	)
}

func safeProviderEnvironment(name string) bool {
	if name == "OPENCODE_API_KEY" {
		return true
	}

	for _, prefix := range []string{"OPENCODE_", "DYLD_", "BUN_", "NODE_", "GIT_", "ZDOTDIR"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}

	return name != "BASH_ENV" && name != "ENV"
}

func installCredential(
	ctx context.Context, process *exec.Cmd, database, integration string, stored selectedCredential, legacy json.RawMessage,
) error {
	if stored.ID == "" && legacy == nil {
		return nil
	}

	directory := filepath.Dir(database)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return errors.New("could not create the isolated OpenCode credential directory")
	}

	file, err := os.OpenFile(database, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("could not create the isolated OpenCode credential database")
	}
	if err := file.Close(); err != nil {
		return errors.New("could not initialize the isolated OpenCode credential database")
	}

	var command *exec.Cmd
	if stored.ID != "" {
		data, _ := json.Marshal([]selectedCredential{stored})
		command = standaloneCommand(ctx, process, "auth", "import")
		command.Stdin = bytes.NewReader(data)
	} else {
		path := filepath.Join(directory, "auth.json")
		content, err := json.Marshal(map[string]json.RawMessage{integration: legacy})
		if err != nil || os.WriteFile(path, content, 0600) != nil {
			return errors.New("could not create the isolated OpenCode credential profile")
		}
		defer os.Remove(path)

		command = standaloneCommand(ctx, process, "auth", "list", "--format", "json")
	}

	if err := command.Run(); err != nil {
		return errors.New("could not import the selected OpenCode account; verify the account with OpenCode or sign in again")
	}

	imported, err := nativeCredential(ctx, database, integration)
	if err != nil || imported.ID == "" || (stored.ID != "" && imported.ID != stored.ID) {
		return errors.New("OpenCode did not recognize the selected account; verify the account with OpenCode or sign in again")
	}

	return nil
}

// knownProviders lists the providers the profile can use: environment and
// saved connections, configured providers, legacy logins and stored accounts.
func knownProviders(
	ctx context.Context, sources []openCodeConfigSource, connections []providerConnections,
	database string, legacy map[string]json.RawMessage,
) (map[string]struct{}, error) {
	providers := make(map[string]struct{})
	for _, entry := range connections {
		providers[entry.ID] = struct{}{}
	}
	for _, source := range sources {
		for provider := range providerDefinitions(source) {
			providers[provider] = struct{}{}
		}
	}
	for id := range legacy {
		providers[strings.TrimRight(id, "/")] = struct{}{}
	}

	if database != "" {
		var stored []struct{ ID string }
		query := "SELECT DISTINCT integration_id AS id FROM credential WHERE integration_id IS NOT NULL"
		if err := nativeCredentialQuery(ctx, database, query, &stored); err != nil {
			return nil, err
		}

		for _, account := range stored {
			providers[account.ID] = struct{}{}
		}
	}

	return providers, nil
}
