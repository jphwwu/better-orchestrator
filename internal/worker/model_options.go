package worker

import (
	"context"
	"slices"
)

// ModelPicker provides the selectable settings for changing the model of an
// existing worker.
type ModelPicker interface {
	ModelOptions(ctx context.Context, checkout string) ([]ModelOption, error)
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
