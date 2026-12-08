package core

import (
	"fmt"

	"github.com/jphwwu/better-orchestrator/internal/codex"
)

// WorkerStartOptions are the inputs a launch preview can resolve without a
// checkout, a task or an open runtime.
type WorkerStartOptions struct {
	Profile      string  `json:"profile,omitempty" jsonschema:"User-local worker profile name"`
	Runtime      Runtime `json:"runtime,omitempty" jsonschema:"Worker runtime: codex, opencode or claude-code"`
	Role         string  `json:"role,omitempty" jsonschema:"Worker role: read-only or writing"`
	Kind         string  `json:"kind,omitempty" jsonschema:"Descriptive worker kind"`
	Model        string  `json:"model,omitempty" jsonschema:"Exact model name where supported"`
	Effort       *string `json:"effort,omitempty" jsonschema:"Reasoning effort where supported"`
	AskApprovals bool    `json:"ask_approvals,omitempty" jsonschema:"Let a writing worker ask for approvals"`

	Reviewer ReviewerOptions `json:"reviewer,omitzero"`
	NoReview bool            `json:"no_review,omitempty" jsonschema:"Start without the profile's review"`
}

type WorkerStartPreview struct {
	Profile      string  `json:"profile,omitempty"`
	Runtime      Runtime `json:"runtime"`
	Role         string  `json:"role"`
	Kind         string  `json:"kind,omitempty"`
	AskApprovals bool    `json:"ask_approvals"`
	codex.ModelSettings

	Reviewer ReviewerOptions `json:"reviewer,omitzero"`
}

func (input StartInput) Options() WorkerStartOptions {
	return WorkerStartOptions{
		Reviewer: input.Reviewer, NoReview: input.NoReview, Profile: input.Profile, Runtime: input.Runtime, Role: input.Role, Kind: input.Kind,
		Model: input.Model, Effort: input.Effort, AskApprovals: input.AskApprovals,
	}
}

func (s *Service) PreviewWorkerStart(options WorkerStartOptions) (WorkerStartPreview, error) {
	if options.Profile != "" {
		profile, err := s.WorkerProfile(options.Profile)
		if err != nil {
			return WorkerStartPreview{}, err
		}

		options = options.withProfile(profile)
	}

	preview, err := resolveWorkerStart(options)
	if err != nil && options.Profile != "" {
		return WorkerStartPreview{}, fmt.Errorf("start with worker profile %q: %w; adjust the start options or edit the profile", options.Profile, err)
	}

	return preview, err
}

func (options WorkerStartOptions) withProfile(profile WorkerProfile) WorkerStartOptions {
	if options.Runtime == "" {
		options.Runtime = profile.Runtime
	}
	if options.Role == "" {
		options.Role = profile.Role
	}
	if options.Kind == "" {
		options.Kind = profile.Kind
	}
	if options.Model == "" {
		options.Model = profile.Model
	}
	if options.Effort == nil && profile.Effort != "" {
		options.Effort = &profile.Effort
	}
	if !options.NoReview {
		options.Reviewer = options.Reviewer.withDefaults(profile.Reviewer)
	}

	return options
}

func resolveWorkerStart(options WorkerStartOptions) (WorkerStartPreview, error) {
	if options.NoReview && (options.Reviewer.requested() || options.Reviewer.VerifyFindings != nil) {
		return WorkerStartPreview{}, fmt.Errorf("cannot combine no_review with reviewer options")
	}

	role := options.Role
	if role == "" {
		role = readOnly
	}
	if role != readOnly && role != writing {
		return WorkerStartPreview{}, fmt.Errorf("unsupported worker role %q: use read-only or writing", role)
	}
	if err := options.Reviewer.validate(role); err != nil {
		return WorkerStartPreview{}, err
	}

	runtime := options.Runtime.orDefault()
	settings, err := startModelSettings(runtime, options.Model, options.Effort)
	if err != nil {
		return WorkerStartPreview{}, err
	}

	return WorkerStartPreview{
		Reviewer: options.Reviewer, Profile: options.Profile, Runtime: runtime, Role: role, Kind: workerLabel(options.Kind), ModelSettings: settings,
		AskApprovals: role == writing && options.AskApprovals,
	}, nil
}

func startModelSettings(runtime Runtime, model string, effort *string) (codex.ModelSettings, error) {
	if err := runtime.validateStart(StartInput{Model: model, Effort: effort}); err != nil {
		return codex.ModelSettings{}, err
	}

	settings := codex.ModelSettings{Model: model}
	if effort != nil {
		if runtime == RuntimeCodex {
			if err := codex.ValidateReasoningEffort(*effort); err != nil {
				return codex.ModelSettings{}, err
			}
		}
		settings.Effort = *effort
	}
	return settings, nil
}
