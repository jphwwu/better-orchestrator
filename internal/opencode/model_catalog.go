package opencode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/redact"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// ModelInfo is what OpenCode confirmed over ACP for one model.
type ModelInfo struct {
	// Model is the provider/model name OpenCode selected.
	Model string `json:"model"`
	// Efforts are the reasoning effort variants the model offers, in the
	// order OpenCode lists them. It is empty for a model without variants.
	Efforts []string `json:"efforts"`
	// DefaultEffort is the variant OpenCode starts the model on, empty for
	// a model without variants.
	DefaultEffort string `json:"default_effort,omitempty"`
}

// ValidateModel checks a reviewer's or verifier's model and effort exactly as
// a worker's are checked at start: it opens an ACP session in the read-only
// sandbox and selects them over ACP. It sends no prompt, deletes the session
// and removes the runtime directory before it returns.
func (Backend) ValidateModel(ctx context.Context, repository string, stateDirectories []string, settings worker.ModelSettings) error {
	_, err := inspectModel(ctx, repository, stateDirectories, settings)
	return err
}

// CheckModel asks OpenCode over ACP whether it accepts model and which effort
// variants it offers for it. It is the check a worker's start runs, without a
// repository: the session opens in an empty scratch folder, which is also
// what a reviewer's check uses, because OpenCode's project configuration is
// off for workers anyway. It sends no prompt and leaves no session behind.
func CheckModel(ctx context.Context, model string, stateDirectories []string) (ModelInfo, error) {
	if err := ValidateModelName(model); err != nil {
		return ModelInfo{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, worker.StartupTimeout)
	defer cancel()

	scratch, cleanup, err := scratchCheckout()
	if err != nil {
		return ModelInfo{}, err
	}
	defer cleanup()

	return inspectModel(ctx, scratch, stateDirectories, worker.ModelSettings{Model: model})
}

// ValidateModelName checks that model has the provider/model shape OpenCode
// expects, without asking OpenCode.
func ValidateModelName(model string) error {
	provider, name, found := strings.Cut(model, "/")
	if !found || provider == "" || name == "" || strings.ContainsAny(model, " \r\n\t") {
		return errors.New("specify an OpenCode model as provider/model")
	}

	return nil
}

func inspectModel(ctx context.Context, repository string, stateDirectories []string, settings worker.ModelSettings) (ModelInfo, error) {
	policy := WorkerPolicy{Checkout: repository, StateDirectories: stateDirectories}
	session, launch, err := launchSandboxed(ctx, ctx, policy, settings.Model, settings.Effort)
	if err != nil {
		return ModelInfo{}, err
	}
	defer session.Close()

	return session.checkSettings(ctx, policy, launch.model, settings)
}

// checkSettings selects the settings in a fresh session of a started process
// and deletes the session again. It returns what OpenCode confirmed. The
// caller closes the process.
func (s *Session) checkSettings(ctx context.Context, policy WorkerPolicy, model string, settings worker.ModelSettings) (ModelInfo, error) {
	if err := s.handshake(ctx); err != nil {
		return ModelInfo{}, err
	}
	options, err := s.createSession(ctx, policy, nil)
	defer s.deleteOwnSession(nil)
	if err != nil {
		return ModelInfo{}, err
	}

	confirmed, err := s.selectSettings(ctx, options, model, settings.Effort)
	if err != nil {
		if ctx.Err() != nil {
			return ModelInfo{}, fmt.Errorf("check the OpenCode model settings over ACP: %w", ctx.Err())
		}
		return ModelInfo{}, fmt.Errorf("OpenCode rejected the %s over ACP: %w", describeSettings(settings), err)
	}

	return ModelInfo{
		Model: s.modelID, Efforts: confirmed.values("effort"), DefaultEffort: confirmed.current("effort"),
	}, nil
}

func describeSettings(settings worker.ModelSettings) string {
	switch {
	case settings.Model != "" && settings.Effort != "":
		return fmt.Sprintf("model %q with effort %q", settings.Model, settings.Effort)
	case settings.Model != "":
		return fmt.Sprintf("model %q", settings.Model)
	default:
		return fmt.Sprintf("effort %q", settings.Effort)
	}
}

// ListModels returns the models OpenCode lists, one provider/model name each,
// in OpenCode's order. It runs `opencode models` in the read-only worker
// sandbox with the credentials a worker would use, so the list is what a
// worker can pick from. With a provider it keeps only that provider's models.
func ListModels(ctx context.Context, provider string, stateDirectories []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, worker.StartupTimeout)
	defer cancel()

	scratch, cleanup, err := scratchCheckout()
	if err != nil {
		return nil, err
	}
	defer cleanup()

	launch, err := sandboxedCommand(ctx, ctx, WorkerPolicy{Checkout: scratch, StateDirectories: stateDirectories}, "", "")
	if err != nil {
		return nil, err
	}
	defer launch.cleanup()

	command := standaloneCommand(ctx, launch.process, "models")
	var failure strings.Builder
	command.Stderr = &failure
	output, err := command.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("list the OpenCode models: %w", ctx.Err())
		}
		if cause := providerMessage(redact.New(redact.Environment(command.Env)).Text(failure.String())); cause != "" {
			return nil, fmt.Errorf("could not list the OpenCode models: %s", cause)
		}
		return nil, errors.New("could not list the OpenCode models; check the installation and the provider logins with opencode")
	}

	return filterModels(parseModels(string(output)), provider)
}

// parseModels reads the output of `opencode models`: one name per line.
func parseModels(output string) []string {
	var models []string
	for line := range strings.SplitSeq(output, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			models = append(models, name)
		}
	}

	return models
}

// filterModels keeps the models of one provider; an empty provider keeps
// all. A provider with no model is an error that names the providers there
// are, so a typo is easy to see.
func filterModels(models []string, provider string) ([]string, error) {
	provider = strings.TrimSuffix(provider, "/")
	if provider == "" {
		return models, nil
	}

	var kept []string
	var providers []string
	for _, model := range models {
		name, _, _ := strings.Cut(model, "/")
		if !slices.Contains(providers, name) {
			providers = append(providers, name)
		}
		if name == provider {
			kept = append(kept, model)
		}
	}
	if len(kept) == 0 {
		slices.Sort(providers)
		return nil, fmt.Errorf("OpenCode lists no models for provider %q (providers: %s)", provider, strings.Join(providers, ", "))
	}

	return kept, nil
}

// scratchCheckout makes an empty folder to open ACP sessions in, outside any
// repository.
func scratchCheckout() (string, func(), error) {
	directory, err := os.MkdirTemp("", "better-orchestrator-models-")
	if err != nil {
		return "", nil, fmt.Errorf("create the model check directory: %w", err)
	}

	cleanup := func() { _ = os.RemoveAll(directory) }
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("resolve the model check directory: %w", err)
	}

	return resolved, cleanup, nil
}
