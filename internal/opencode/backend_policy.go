package opencode

import (
	"errors"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func (Backend) ValidateStartModel(model string, effort *string) error {
	if effort != nil && strings.TrimSpace(*effort) == "" {
		return errors.New("reasoning effort must not be empty")
	}
	if model != "" {
		return ValidateModelName(model)
	}
	return nil
}

func (Backend) ModelChange() worker.ModelChange {
	return worker.ModelChange{ReopenMissingModel: "specify an OpenCode model as provider/model"}
}

func (Backend) SignInProvider(model string) (string, string) {
	provider, _, _ := strings.Cut(model, "/")
	return provider, "OpenCode is installed; it signs in per provider, and a start with a model checks that provider"
}

func (Backend) ModelChecks() worker.ModelChecks {
	return worker.ModelChecks{AtStart: true}
}
