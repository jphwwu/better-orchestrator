package keychain

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestKeyReadsTheGenericPasswordOfTheServiceName(t *testing.T) {
	var got []string
	store := NewWithRunner(func(_ context.Context, args ...string) ([]byte, error) {
		got = args
		return []byte("test-key\n"), nil
	}, "/opt/bo/better-orchestrator")

	key, err := store.Key(t.Context(), OpenRouterService)

	if err != nil || key != "test-key" {
		t.Fatalf("Key = %q, %v", key, err)
	}
	want := []string{"find-generic-password", "-a", "better-orchestrator", "-s", OpenRouterService, "-w"}
	if !slices.Equal(got, want) {
		t.Errorf("args = %v, want %v", got, want)
	}
}

func TestMissingEntryIsNotFound(t *testing.T) {
	for name, run := range map[string]Runner{
		"exit 44": func(context.Context, ...string) ([]byte, error) { return nil, ExitStatus(44) },
		"empty":   func(context.Context, ...string) ([]byte, error) { return []byte("\n"), nil },
	} {
		if _, err := NewWithRunner(run, "").Key(t.Context(), OpenCodeGoService); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: error = %v, want ErrNotFound", name, err)
		}
	}
}

func TestFailureNeverCarriesWhatSecurityPrinted(t *testing.T) {
	store := NewWithRunner(func(context.Context, ...string) ([]byte, error) {
		return []byte("test-key"), errors.New("test-key leaked into the error")
	}, "")

	_, err := store.Key(t.Context(), OpenCodeGoService)

	if err == nil || errors.Is(err, ErrNotFound) || strings.Contains(err.Error(), "test-key") {
		t.Fatalf("error = %v", err)
	}
}

func TestAPromptNobodyAnswersEndsTheRead(t *testing.T) {
	store := NewWithRunner(func(ctx context.Context, _ ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, "")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	_, err := store.Key(ctx, OpenCodeGoService)

	if err == nil || !strings.Contains(err.Error(), "did not answer in time") {
		t.Fatalf("error = %v", err)
	}
}

func TestSetupCommandGivesOnlyTheServiceBinaryAccessAndPromptsForTheKey(t *testing.T) {
	command := NewWithRunner(nil, "/Users/me/My Tools/better-orchestrator").SetupCommand(OpenRouterService)

	want := "security add-generic-password -U -a better-orchestrator -s better-orchestrator-openrouter -T '/Users/me/My Tools/better-orchestrator' -w"
	if command != want {
		t.Errorf("command = %q\nwant      %q", command, want)
	}
}
