package core

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// SignInCheck answers whether the user is signed in to a runtime, by its
// runtime ID. For OpenCode the provider is the one of the chosen model, empty
// when none is chosen. A non-nil error is the refusal, with its fix.
type SignInCheck func(ctx context.Context, runtime, provider string) error

// SetSignInCheck makes Start and PreviewWorkerStart refuse a runtime that is
// not signed in, before any worker or worktree exists. The default is no check.
func (s *Service) SetSignInCheck(check SignInCheck) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signInCheck = check
}

func (s *Service) checkStartRuntime(ctx context.Context, launch resolvedStart, repository string) error {
	if launch.ProjectOnly {
		if err := copilot.CheckProjectRuntime(ctx); err != nil {
			return err
		}
	}
	s.mu.Lock()
	check := s.signInCheck
	s.mu.Unlock()
	if check != nil {
		provider, _ := s.signInProvider(launch.Runtime, launch.ModelSettings.Model)
		if err := check(ctx, string(launch.Runtime), provider); err != nil {
			return s.withInstalledRuntimes(ctx, launch.Runtime, err)
		}
	}
	if launch.Runtime == RuntimeCopilot {
		// A writing worker's own checkout and temporary directory are
		// known only when it opens. The admission check reads the selected
		// files without treating the owner's repository as worker-writable.
		// The registered backend, since it names the directory the worker's
		// open reads too.
		validator, ok := s.backends.Registered(worker.Runtime(launch.Runtime)).(interface {
			ValidateConfiguration(access worker.StartAccess, repository string) error
		})
		if !ok {
			return nil
		}
		return validator.ValidateConfiguration(launch.StartAccess, "")
	}
	if launch.Runtime != RuntimeCodex || len(launch.MCPServers) == 0 {
		return nil
	}

	backend, err := s.backendFor(launch.Runtime)
	if err != nil {
		return err
	}
	if validator, ok := backend.(interface {
		ValidateMCPServerSelection(ctx context.Context, repository string, selected []string) error
	}); ok {
		return validator.ValidateMCPServerSelection(ctx, repository, launch.MCPServers)
	}
	return nil
}

func (s *Service) signInProvider(runtime Runtime, model string) (string, string) {
	backend, _ := s.backendFor(runtime)
	if signIn, ok := backend.(worker.ProviderSignIn); ok {
		return signIn.SignInProvider(model)
	}
	return "", ""
}

// withInstalledRuntimes adds to the refusal of a runtime whose program is not
// installed the runtimes that are installed and signed in, so the start can be
// repeated with one of them. Any other refusal passes unchanged.
func (s *Service) withInstalledRuntimes(ctx context.Context, runtime Runtime, err error) error {
	var missing interface{ RuntimeMissing() bool }
	if !errors.As(err, &missing) || !missing.RuntimeMissing() {
		return err
	}
	var usable []string
	for _, other := range s.backends.Runtimes() {
		if Runtime(other) != runtime && s.signInOf(ctx, Runtime(other)).State == SignInYes {
			usable = append(usable, string(other))
		}
	}
	if len(usable) == 0 {
		return fmt.Errorf("%w; no other runtime is installed and signed in", err)
	}
	return fmt.Errorf("%w; installed and signed-in runtimes: %s; list_models shows the models of each", err, strings.Join(usable, ", "))
}
