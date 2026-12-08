package opencode

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestModelCheckReportsTheEffortVariantsOfTheAcceptedModel(t *testing.T) {
	for _, tt := range []struct {
		model, effort string
		want          ModelInfo
	}{
		{"local/fast", "", ModelInfo{Model: "local/fast", Efforts: []string{"default", "low", "high"}, DefaultEffort: "low"}},
		{"local/fast", "high", ModelInfo{Model: "local/fast", Efforts: []string{"default", "low", "high"}, DefaultEffort: "high"}},
		{"local/plain", "", ModelInfo{Model: "local/plain"}},
	} {
		t.Run(tt.model+"/"+tt.effort, func(t *testing.T) {
			script, _ := scriptedModelCheck(t, "local/fast local/plain", "")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			session, _ := checkedSession(t, ctx, script)
			defer session.Close()

			got, err := session.checkSettings(ctx, WorkerPolicy{Checkout: t.TempDir()}, tt.model, worker.ModelSettings{Model: tt.model, Effort: tt.effort})

			if err != nil || got.Model != tt.want.Model || !slices.Equal(got.Efforts, tt.want.Efforts) || got.DefaultEffort != tt.want.DefaultEffort {
				t.Fatalf("model info = %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

func TestSessionRemembersTheSettingsOpenCodeConfirmed(t *testing.T) {
	for _, tt := range []struct {
		model, effort, wantModel, wantEffort string
	}{
		{"", "", "local/default", "low"},
		{"local/fast", "", "local/fast", "low"},
		{"local/fast", "high", "local/fast", "high"},
		{"local/plain", "", "local/plain", ""},
	} {
		t.Run(tt.model+"/"+tt.effort, func(t *testing.T) {
			script, _ := scriptedModelCheck(t, "local/fast local/plain", "")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			session, _ := checkedSession(t, ctx, script)
			defer session.Close()

			err := session.initialize(ctx, WorkerPolicy{Checkout: t.TempDir()}, tt.model, tt.effort, "", nil)

			if err != nil || session.modelID != tt.wantModel || session.effort != tt.wantEffort {
				t.Fatalf("model %q, effort %q, error %v; want %q and %q", session.modelID, session.effort, err, tt.wantModel, tt.wantEffort)
			}
		})
	}
}

func TestParseAndFilterModels(t *testing.T) {
	models := parseModels("github-copilot/gpt-5.6-luna\n\n  openai/gpt-6.2-sol \ngithub-copilot/claude-fable-5\r\nopencode-go/glm-5.3\n")
	want := []string{"github-copilot/gpt-5.6-luna", "openai/gpt-6.2-sol", "github-copilot/claude-fable-5", "opencode-go/glm-5.3"}
	if !slices.Equal(models, want) {
		t.Fatalf("parsed models = %q, want %q", models, want)
	}

	for provider, wantKept := range map[string][]string{
		"":                want,
		"github-copilot":  {"github-copilot/gpt-5.6-luna", "github-copilot/claude-fable-5"},
		"github-copilot/": {"github-copilot/gpt-5.6-luna", "github-copilot/claude-fable-5"},
		"opencode-go":     {"opencode-go/glm-5.3"},
	} {
		if kept, err := filterModels(models, provider); err != nil || !slices.Equal(kept, wantKept) {
			t.Errorf("provider %q kept %q, %v; want %q", provider, kept, err, wantKept)
		}
	}

	// A provider that is only a prefix of another must not match it.
	if _, err := filterModels(models, "open"); err == nil ||
		!strings.Contains(err.Error(), `no models for provider "open"`) ||
		!strings.Contains(err.Error(), "github-copilot, openai, opencode-go") {
		t.Errorf("unknown provider error = %v", err)
	}
}

func TestCheckModelNeedsAProviderAndModel(t *testing.T) {
	for _, model := range []string{"", "fast", "local/", "/fast", "local/fast model"} {
		if _, err := CheckModel(t.Context(), model, nil); err == nil || !strings.Contains(err.Error(), "provider/model") {
			t.Errorf("CheckModel(%q) error = %v", model, err)
		}
	}
}

func TestPromptRejectedAsUnsupportedModelNamesTheModel(t *testing.T) {
	script := `
while IFS= read -r line; do
	id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
	case "$line" in
	*'"method":"session/prompt"'*) printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"The requested model is not supported"}}\n' "$id" ;;
	*) printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id" ;;
	esac
done
`
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	session, _ := checkedSession(t, ctx, script)
	defer session.Close()
	session.sessionID, session.modelID = "ses_test", "github-copilot/gpt-5.6-luna"

	_, err := session.Run(ctx, "Work.", nil, nil)

	var rejected *worker.ModelRejectedError
	if !errors.As(err, &rejected) || rejected.Model != "github-copilot/gpt-5.6-luna" ||
		!strings.Contains(err.Error(), "the provider rejected model github-copilot/gpt-5.6-luna") ||
		!strings.Contains(err.Error(), "Provider message: The requested model is not supported") {
		t.Fatalf("prompt error = %v", err)
	}
}

func TestOnlyAProviderRefusalOfTheModelIsAModelRejection(t *testing.T) {
	failure := func(text string) message { return message{Error: &rpcError{Code: -32603, Message: text}} }
	for text, want := range map[string]bool{
		"The requested model is not supported":   true,
		"The requested model is not supported.":  true,
		"model_not_supported":                    true,
		"Insufficient balance for this provider": false,
		"Rate limit exceeded for model gpt-5.6":  false,
		"Internal error: storage is busy":        false,
		// Near misses: the phrase is part of a longer text, or the failure
		// is about something else than the model.
		"Image input is not supported by this model":                       false,
		"Tool use is not supported; the model is not supported on batches": false,
		"Service unavailable: the model backend is down, try again":        false,
		"Upstream error: unsupported model parameter temperature":          false,
		"Request failed (model_not_supported_region is not an error code)": false,
	} {
		var rejected modelRejection
		if got := errors.As(decodeResult("session/prompt", "", failure(text), nil), &rejected); got != want {
			t.Errorf("prompt error %q: rejection = %v, want %v", text, got, want)
		}
	}

	// The provider's error code counts whatever the message says.
	coded := failure("Request failed")
	coded.Error.Data = &struct {
		ErrorName string `json:"errorName"`
	}{ErrorName: "model_not_supported"}
	var coding modelRejection
	if !errors.As(decodeResult("session/prompt", "", coded, nil), &coding) {
		t.Error("the model_not_supported error code was not reported as a rejection")
	}

	// A refused model option fails a start; it is not a prompt rejection.
	var rejected modelRejection
	if errors.As(decodeResult("session/set_config_option", "model", failure("The requested model is not supported"), nil), &rejected) {
		t.Error("a refused model option was reported as a prompt rejection")
	}
}
