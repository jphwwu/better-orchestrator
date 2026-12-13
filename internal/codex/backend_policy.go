package codex

import (
	"context"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func (*Backend) ValidateStartModel(_ string, effort *string) error {
	if effort != nil {
		return ValidateReasoningEffort(*effort)
	}
	return nil
}

func (*Backend) ModelChange() worker.ModelChange {
	return worker.ModelChange{InSession: true}
}

func (*Backend) CountCommandsWithoutWaiting() bool { return true }

func (b *Backend) ModelOptions(ctx context.Context, checkout string) ([]worker.ModelOption, error) {
	return ModelOptions(ctx, b.Binary, checkout)
}
