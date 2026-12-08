package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// BillingMode labels how a provider account is billed.
type BillingMode = worker.BillingMode

const (
	BillingUnknown = worker.BillingUnknown
	BillingChatGPT = worker.BillingChatGPT
	BillingAPI     = worker.BillingAPI
	BillingCopilot = worker.BillingCopilot
)

// Access describes the verified provider account a session uses.
type Access = worker.Access

func (s *Session) Access() Access {
	return s.access
}

func (s *Session) AccessForPrompt(ctx context.Context) Access {
	if s.hasPrompted && s.access.BillingMode != BillingUnknown {
		provider, _ := s.Model()
		if current := providerAccess(ctx, s.process, provider); current != s.access {
			// ACP cannot say whether a running process switched accounts.
			s.access = Access{BillingMode: BillingUnknown}
		}
	}

	s.hasPrompted = true
	return s.access
}

func providerAccess(ctx context.Context, process *exec.Cmd, provider string) Access {
	const lookupTimeout = 2 * time.Second
	unknown := unknownAccess()
	if _, known := accessResolvers[provider]; !known {
		return unknown
	}

	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()

	var integrations []struct {
		ID          string
		Connections []authConnection
	}
	if !readMetadata(ctx, process, &integrations, "auth", "list", "--format", "json") {
		return unknown
	}

	var connections []authConnection
	for _, integration := range integrations {
		if integration.ID == provider {
			connections = append(connections, integration.Connections...)
		}
	}

	access := connectionAccess(provider, connections)
	if access == unknown || hasProviderOverride(ctx, process, provider) {
		return unknown
	}

	return access
}

type authConnection struct {
	Type, Method, Name, ID string
}

const (
	providerOpenAI  = "openai"
	providerCopilot = "github-copilot"

	connectionCredential = "credential"
	connectionEnv        = "env"
	methodOAuth          = "oauth"
	methodKey            = "key"
)

// accessResolvers lists the providers whose billing path is known and how to
// read it from their auth entries. Every other provider is unknown.
var accessResolvers = map[string]func([]authConnection) Access{
	providerOpenAI:  openAIAccess,
	providerCopilot: copilotAccess,
}

func unknownAccess() Access {
	return Access{BillingMode: BillingUnknown}
}

func connectionAccess(provider string, connections []authConnection) Access {
	if resolve, known := accessResolvers[provider]; known {
		return resolve(connections)
	}

	return unknownAccess()
}

// copilotAccess reports Copilot AI credits for exactly one stored OAuth
// sign-in. Several accounts, a key or environment variables leave the billing
// path unknown. It sets no CredentialID, so no quota report is looked up: the
// remaining AI credits come from the Copilot CLI's own sign-in
// (internal/copilotquota), never from OpenCode's stored token.
func copilotAccess(connections []authConnection) Access {
	if len(connections) == 1 {
		connection := connections[0]
		if connection.Type == connectionCredential && connection.Method == methodOAuth && connection.ID != "" {
			return Access{BillingMode: BillingCopilot}
		}
	}

	return unknownAccess()
}

func openAIAccess(connections []authConnection) Access {
	unknown := unknownAccess()
	var stored []authConnection
	var environment []authConnection
	for _, connection := range connections {
		switch connection.Type {
		case connectionCredential:
			stored = append(stored, connection)
		case connectionEnv:
			environment = append(environment, connection)
		default:
			return unknown
		}
	}

	// The stored account takes precedence over environment connections.
	switch {
	case len(stored) > 1:
		return unknown
	case len(stored) == 1 && stored[0].ID != "":
		switch stored[0].Method {
		case methodOAuth:
			return Access{BillingMode: BillingChatGPT, CredentialID: stored[0].ID}
		case methodKey:
			return Access{BillingMode: BillingAPI, CredentialID: stored[0].ID}
		}
	case len(stored) == 0 && len(environment) == 1 && environment[0].Name == "OPENAI_API_KEY":
		return Access{BillingMode: BillingAPI}
	}

	return unknown
}

func hasProviderOverride(ctx context.Context, process *exec.Cmd, provider string) bool {
	var sources []struct {
		Info struct {
			Providers    map[string]struct{}
			Provider     map[string]struct{}
			Integrations map[string]struct{}
		}
	}
	if !readMetadata(ctx, process, &sources, "debug", "config") {
		return true
	}

	for _, source := range sources {
		_, providerOverride := source.Info.Providers[provider]
		_, legacyOverride := source.Info.Provider[provider]
		_, integrationOverride := source.Info.Integrations[provider]
		if providerOverride || legacyOverride || integrationOverride {
			return true
		}
	}

	return false
}

func readMetadata(ctx context.Context, process *exec.Cmd, result any, args ...string) bool {
	command := standaloneCommand(ctx, process, args...)

	// The commands' raw output can include connection labels or local config.
	// Keep only the typed projection and discard all diagnostics.
	output, err := command.Output()
	output = bytes.TrimSpace(output)
	return err == nil && len(output) > 0 && output[0] == '[' && json.Unmarshal(output, result) == nil
}

func standaloneCommand(ctx context.Context, process *exec.Cmd, args ...string) *exec.Cmd {
	invocation := append([]string{}, process.Args[1:len(process.Args)-1]...)
	invocation = append(invocation, "--standalone")
	command := exec.CommandContext(ctx, process.Path, append(invocation, args...)...)
	command.Dir, command.Env = process.Dir, process.Env
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = time.Second

	return command
}
