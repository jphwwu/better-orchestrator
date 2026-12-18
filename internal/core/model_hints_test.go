package core

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type missingRuntimeError struct{}

func (missingRuntimeError) Error() string        { return "OpenCode is not installed or not found" }
func (missingRuntimeError) RuntimeMissing() bool { return true }

func TestStartWithAMissingRuntimeNamesTheInstalledOnes(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.SetSignInCheck(func(_ context.Context, runtime, _ string) error {
		if runtime == "opencode" || runtime == "claude-code" {
			return missingRuntimeError{}
		}
		return nil
	})

	_, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Task: "Read"})

	if err == nil {
		t.Fatal("Start succeeded with a missing runtime")
	}
	for _, want := range []string{"not installed", "installed and signed-in runtimes: codex, copilot", "list_models"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "claude-code") {
		t.Errorf("error %q names a runtime that is missing too", err)
	}
}

func TestSignedOutRefusalGetsNoInstalledRuntimeHint(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.SetSignInCheck(func(context.Context, string, string) error { return errors.New("not signed in") })

	_, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Task: "Read"})

	if err == nil || err.Error() != "not signed in" {
		t.Fatalf("Start returned %v, want the refusal unchanged", err)
	}
}

func TestOpenCodeFamilyRefusalNamesTheFullIDs(t *testing.T) {
	t.Parallel()
	repo := initStartupTestRepository(t)
	service := newStartupTestService(t, t.TempDir(), startupTestBackend{})
	service.models.override = map[Runtime]modelSource{
		RuntimeOpenCode: {Name: "fake", Fetch: func(context.Context) ([]CatalogModel, error) {
			return []CatalogModel{{Model: "github-copilot/gpt-6.3-astra"}, {Model: "openai/gpt-6.2-astra"}, {Model: "openai/gpt-6.2-sol"}}, nil
		}},
	}

	_, err := service.Start(StartInput{Repository: repo, Runtime: RuntimeOpenCode, Model: "astra", Task: "Read"})

	if err == nil {
		t.Fatal("Start accepted a bare family for OpenCode")
	}
	for _, want := range []string{"provider/model", "only Codex resolves a family", "github-copilot/gpt-6.3-astra", "openai/gpt-6.2-astra"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "gpt-6.2-sol") {
		t.Errorf("error %q names another family", err)
	}
}
