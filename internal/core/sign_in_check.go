package core

import (
	"context"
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

func (s *Service) checkSignedIn(ctx context.Context, launch WorkerStartPreview) error {
	s.mu.Lock()
	check := s.signInCheck
	s.mu.Unlock()
	if check == nil {
		return nil
	}

	provider, _ := s.signInProvider(launch.Runtime, launch.ModelSettings.Model)

	return check(ctx, string(launch.Runtime), provider)
}

func (s *Service) signInProvider(runtime Runtime, model string) (string, string) {
	backend, _ := s.backendFor(runtime)
	if signIn, ok := backend.(worker.ProviderSignIn); ok {
		return signIn.SignInProvider(model)
	}
	return "", ""
}
