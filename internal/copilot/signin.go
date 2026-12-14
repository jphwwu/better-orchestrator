package copilot

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/sandbox"
)

// tokenVariables are the variables Copilot CLI signs in with. A worker gets
// none of them, because its commands would inherit the token.
var tokenVariables = []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"}

// SignedIn reports whether a worker's Copilot CLI will be signed in. It asks
// the CLI as a worker runs it, with the worker's environment and an empty
// home, so only a sign-in stored outside both counts.
func SignedIn(ctx context.Context, binary string) error {
	home, err := os.MkdirTemp("", sandbox.RuntimeDirectoryPrefix+"copilot-")
	if err != nil {
		return fmt.Errorf("create a home for the Copilot CLI sign-in check: %w", err)
	}
	defer os.RemoveAll(home)

	err = copilotquota.SignedInWith(ctx, binary, append(inheritedEnvironment(), homeVariable+"="+home))
	if !errors.Is(err, copilotquota.ErrNotSignedIn) {
		return err
	}
	for _, name := range tokenVariables {
		if os.Getenv(name) != "" {
			return fmt.Errorf("%w: a worker uses only the stored login, and the token in %s does not count, because the worker's commands would inherit it", err, name)
		}
	}
	return err
}
