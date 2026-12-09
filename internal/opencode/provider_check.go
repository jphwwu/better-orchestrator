package opencode

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"time"
)

const providerCheckTimeout = 10 * time.Second

// CheckProvider applies the rule a worker's start applies to an explicitly
// chosen provider (checkProviderCoverage over knownProviders), without
// starting a worker. It returns a *NotConnectedError only when the profile
// certainly does not cover the provider. When it cannot decide, because
// OpenCode or its metadata is unreadable, it returns nil: the worker's own
// start then gives the final answer.
func CheckProvider(ctx context.Context, binary, provider string) error {
	if provider == "" {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, providerCheckTimeout)
	defer cancel()

	// The in-memory database keeps the probe from writing OpenCode's own; the
	// stored accounts are read separately, as the worker does.
	probe := &exec.Cmd{Path: binary, Args: []string{binary, "acp"}, Env: append(os.Environ(), InMemoryDatabaseEnv)}
	var sources []openCodeConfigSource
	var connections []providerConnections
	if !readMetadata(ctx, probe, &sources, "debug", "config") || !readMetadata(ctx, probe, &connections, "auth", "list", "--format", "json") {
		return nil
	}

	login, err := findLoginFiles(WorkerPolicy{})
	if err != nil {
		return nil
	}
	var legacy map[string]json.RawMessage
	if login.database == "" {
		if legacy, err = legacyCredentials(login.legacy); err != nil {
			return nil
		}
	}

	known, err := knownProviders(ctx, sources, connections, login.database, legacy)
	if err != nil {
		return nil
	}
	definitions := configuredProviders(sources, modelSelection{ProviderID: provider})

	err = checkProviderCoverage(provider, known, sdkEnvironmentProvider(provider, definitions) != "")
	if _, certain := err.(*NotConnectedError); certain {
		return err
	}

	return nil
}
