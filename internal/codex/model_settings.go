package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

var ErrModelChangeRejected = worker.ErrModelChangeRejected

// ModelSettings select a model and a reasoning effort level.
type ModelSettings = worker.ModelSettings

func ValidateReasoningEffort(effort string) error {
	switch effort {
	case "low", "medium", "high", "xhigh", "max", "ultra":
		return nil
	default:
		return fmt.Errorf("unsupported reasoning effort %q: use low, medium, high, xhigh, max, or ultra", effort)
	}
}

// verifySettings reports a mismatch between requested and effective model
// settings.
func verifySettings(expected, effective ModelSettings) error {
	if expected.Model != "" && expected.Model != effective.Model {
		return fmt.Errorf("Codex applied model %q, expected %q", effective.Model, expected.Model)
	}
	if expected.Effort != "" && expected.Effort != effective.Effort {
		return fmt.Errorf("Codex applied reasoning effort %q, expected %q", effective.Effort, expected.Effort)
	}

	return nil
}

type ModelOption struct {
	Model            string        `json:"model"`
	DefaultEffort    string        `json:"defaultReasoningEffort"`
	IsDefault        bool          `json:"isDefault"`
	SupportedEfforts []ModelEffort `json:"supportedReasoningEfforts"`
}

type ModelEffort struct {
	Effort string `json:"reasoningEffort"`
}

func (m ModelOption) Supports(effort string) bool {
	return slices.ContainsFunc(m.SupportedEfforts, func(option ModelEffort) bool { return option.Effort == effort })
}

func (s *Session) ResolveModelChange(ctx context.Context, change ModelSettings) (ModelSettings, error) {
	return s.resolveModelChange(ctx, s.settings, change)
}

func (s *Session) resolveModelChange(ctx context.Context, current, change ModelSettings) (ModelSettings, error) {
	options, err := s.modelOptions(ctx, true)
	if err != nil {
		return ModelSettings{}, err
	}

	model := change.Model
	if model == "" {
		model = current.Model
	}

	index := slices.IndexFunc(options, func(option ModelOption) bool { return option.Model == model })
	if index < 0 {
		return ModelSettings{}, fmt.Errorf("%w: unsupported Codex model %q", ErrModelChangeRejected, model)
	}

	option := options[index]
	effort := change.Effort
	if effort == "" && model == current.Model && option.Supports(current.Effort) {
		effort = current.Effort
	}

	if effort == "" {
		effort = option.DefaultEffort
	}

	if !option.Supports(effort) {
		return ModelSettings{}, fmt.Errorf("%w: unsupported reasoning effort %q for model %q", ErrModelChangeRejected, effort, model)
	}

	return ModelSettings{Model: model, Effort: effort}, nil
}

func (s *Session) VerifiedModelSettings() ModelSettings {
	return s.settings
}

func ModelOptions(ctx context.Context, binary, repository string) ([]ModelOption, error) {
	session, err := openAppServer(ctx, binary, repository, nil)
	if err != nil {
		return nil, err
	}
	defer session.Close()

	if err := session.initialize(ctx); err != nil {
		return nil, err
	}

	return session.modelOptions(ctx, false)
}

func (s *Session) modelOptions(ctx context.Context, includeHidden bool) ([]ModelOption, error) {
	options := make([]ModelOption, 0)
	cursors := make(map[string]bool)
	params := map[string]any{"includeHidden": includeHidden}
	for {
		var page struct {
			Data       []ModelOption `json:"data"`
			NextCursor string        `json:"nextCursor"`
		}
		if err := s.call(ctx, "model/list", params, &page, nil); err != nil {
			return nil, fmt.Errorf("read Codex model options: %w", err)
		}

		options = append(options, page.Data...)
		if page.NextCursor == "" {
			return options, nil
		}

		if cursors[page.NextCursor] {
			return nil, fmt.Errorf("Codex returned a repeated model list cursor")
		}

		cursors[page.NextCursor] = true
		params["cursor"] = page.NextCursor
	}
}

type pendingModelChange struct {
	expected ModelSettings
	observed *ModelSettings
	started  bool
	verified func(ModelSettings) error
}

func (s *Session) observeModelSettings(event message, change *pendingModelChange) error {
	if event.Method != "thread/settings/updated" || change.verified == nil {
		return nil
	}

	var notification struct {
		ThreadID string        `json:"threadId"`
		Settings ModelSettings `json:"threadSettings"`
	}
	if err := json.Unmarshal(event.Params, &notification); err != nil {
		return err
	}

	if notification.ThreadID != s.thread {
		return nil
	}

	change.observed = &notification.Settings
	return s.verifyModelChange(change)
}

func (s *Session) verifyModelChange(change *pendingModelChange) error {
	if !change.started || change.verified == nil {
		return nil
	}

	settings := s.settings
	if change.observed != nil {
		settings = *change.observed
	} else if change.expected != settings {
		return nil
	}

	if err := verifySettings(change.expected, settings); err != nil {
		return fmt.Errorf("%w: %v", ErrModelChangeRejected, err)
	}

	s.settings = settings
	if err := change.verified(settings); err != nil {
		return err
	}

	s.publishUsageSettings()
	change.verified = nil
	return nil
}
