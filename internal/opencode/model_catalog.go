package opencode

import (
	"context"
	"fmt"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// ValidateModel checks a reviewer's or verifier's model and effort exactly as
// a worker's are checked at start: it opens an ACP session in the read-only
// sandbox and selects them over ACP. It sends no prompt, deletes the session
// and removes the runtime directory before it returns.
func (Backend) ValidateModel(ctx context.Context, repository string, settings worker.ModelSettings) error {
	policy := WorkerPolicy{Checkout: repository}
	session, launch, err := launchSandboxed(ctx, ctx, policy, settings.Model, settings.Effort)
	if err != nil {
		return err
	}
	defer session.Close()

	return session.checkSettings(ctx, policy, launch.model, settings)
}

// checkSettings selects the settings in a fresh session of a started process
// and deletes the session again. The caller closes the process.
func (s *Session) checkSettings(ctx context.Context, policy WorkerPolicy, model string, settings worker.ModelSettings) error {
	if err := s.handshake(ctx); err != nil {
		return err
	}
	options, err := s.createSession(ctx, policy, nil)
	defer s.deleteOwnSession(nil)
	if err != nil {
		return err
	}

	if err := s.selectSettings(ctx, options, model, settings.Effort); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("check the OpenCode model settings over ACP: %w", ctx.Err())
		}
		return fmt.Errorf("OpenCode rejected the %s over ACP: %w", describeSettings(settings), err)
	}

	return nil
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
