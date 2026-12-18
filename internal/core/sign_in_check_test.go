package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// signInRecorder is a fake sign-in check: it records what it was asked and
// answers with err.
type signInRecorder struct {
	mu    sync.Mutex
	asked []string
	err   error
}

func (r *signInRecorder) check(_ context.Context, runtime, provider string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, runtime+"/"+provider)

	return r.err
}

func (r *signInRecorder) questions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.asked...)
}

func (r *signInRecorder) answer(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func signedOutError() error {
	return errors.New("OpenCode is not signed in (provider github-copilot not connected); sign in with: opencode auth login")
}

func worktreeCount(t *testing.T, repo string) int {
	t.Helper()
	output, err := gitOutput(t.Context(), repo, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}

	return strings.Count(output, "worktree ")
}

func TestStartRefusesAnUnsignedRuntimeBeforeCreatingAnything(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	recorder := &signInRecorder{err: signedOutError()}
	service.SetSignInCheck(recorder.check)

	_, err := service.Start(StartInput{
		Repository: repo, Runtime: RuntimeOpenCode, Role: writing, Model: "github-copilot/gpt-5", Task: "Write",
	})

	if err == nil || !strings.Contains(err.Error(), "opencode auth login") {
		t.Fatalf("Start returned %v, want the sign-in refusal with its fix", err)
	}
	if got := recorder.questions(); len(got) != 1 || got[0] != "opencode/github-copilot" {
		t.Fatalf("the check was asked %v, want the runtime and the provider of the model", got)
	}
	if workers := service.List().Workers; len(workers) != 0 {
		t.Fatalf("a refused start left workers behind: %+v", workers)
	}
	if count := worktreeCount(t, repo); count != 1 {
		t.Fatalf("a refused start created a worktree: %d worktrees", count)
	}
}

func TestStartContinuesWhenSignedIn(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{err: errors.New("fixture stops here")})
	recorder := &signInRecorder{}
	service.SetSignInCheck(recorder.check)

	if _, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Task: "Read"}); err != nil {
		t.Fatalf("a signed-in start was refused: %v", err)
	}
	if got := recorder.questions(); len(got) != 1 || got[0] != "opencode/" {
		t.Fatalf("without a model the check was asked %v, want the runtime with no provider", got)
	}
}

func TestStartWithProfileChecksTheProfilesRuntime(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	recorder := &signInRecorder{err: signedOutError()}
	service.SetSignInCheck(recorder.check)
	runtime, model := RuntimeOpenCode, "github-copilot/gpt-5"
	if _, err := service.SaveWorkerProfile(WorkerProfileInput{Name: "copilot", Runtime: &runtime, Model: &model}); err != nil {
		t.Fatal(err)
	}

	_, err := service.Start(StartInput{Repository: repo, Profile: "copilot", Task: "Read"})

	if err == nil || !strings.Contains(err.Error(), "opencode auth login") {
		t.Fatalf("Start returned %v, want the sign-in refusal", err)
	}
	if got := recorder.questions(); len(got) != 1 || got[0] != "opencode/github-copilot" {
		t.Fatalf("the check was asked %v, want the profile's runtime and provider", got)
	}
}

func TestPreviewReportsTheSignInProblem(t *testing.T) {
	t.Parallel()
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	recorder := &signInRecorder{err: signedOutError()}
	service.SetSignInCheck(recorder.check)

	_, err := service.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeOpenCode, Model: "github-copilot/gpt-5"})

	if err == nil || !strings.Contains(err.Error(), "opencode auth login") {
		t.Fatalf("the preview returned %v, want the sign-in refusal", err)
	}
}

func TestReplayedStartIsNotRefusedForASignInThatExpiredSince(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{err: errors.New("fixture stops here")})
	recorder := &signInRecorder{}
	service.SetSignInCheck(recorder.check)
	input := StartInput{Repository: repo, Runtime: RuntimeOpenCode, Task: "Read", SubmissionID: "retry-1"}
	first, err := service.Start(input)
	if err != nil {
		t.Fatal(err)
	}

	recorder.answer(signedOutError())
	second, err := service.Start(input)

	if err != nil || second.RequestID != first.RequestID {
		t.Fatalf("the retry returned %+v, %v, want the first receipt", second, err)
	}
}
