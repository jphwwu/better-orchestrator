package core

import (
	"strings"
	"testing"
)

func TestRuntimeStartRefusalOrder(t *testing.T) {
	t.Parallel()
	s := capabilityService(t, nil)
	blank := " "
	for _, test := range []struct {
		name    string
		options WorkerStartOptions
		want    string
	}{
		{"Copilot GitHub reads", WorkerStartOptions{Runtime: RuntimeCopilot, GitHubRead: []string{"owner/repo"}}, "github_read requires Codex, Claude Code or OpenCode"},
		{"OpenCode effort before malformed model", WorkerStartOptions{Runtime: RuntimeOpenCode, Model: "bare", Effort: &blank}, "reasoning effort must not be empty"},
		{"Claude Code explicit effort", WorkerStartOptions{Runtime: RuntimeClaudeCode, Effort: &blank}, "Claude Code uses its configured model and reasoning settings"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := s.PreviewWorkerStart(test.options); err == nil || err.Error() != test.want {
				t.Fatalf("preview error = %v, want %q", err, test.want)
			}
		})
	}
	_, err := s.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeCopilot, Role: writing, Model: "provider/model"})
	if err == nil || !strings.Contains(err.Error(), "bare model ID") {
		t.Fatalf("preview error = %v, want the model check of a writer", err)
	}
}

func TestUnknownRuntimeIsRefusedWithTheRuntimesTheBuildOffers(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, nil)
	_, capabilitiesErr := service.RuntimeCapabilities(t.Context(), RuntimeCapabilitiesInput{Runtime: "gemini"})
	_, modelsErr := service.ListModels(t.Context(), ModelCatalogInput{Runtime: "gemini"})
	for _, err := range []error{capabilitiesErr, modelsErr} {
		if err == nil || !strings.HasSuffix(err.Error(), "use codex, opencode, claude-code or copilot") {
			t.Errorf("unknown runtime = %v", err)
		}
	}
}

func TestCopilotWorkersPassTheStartChecks(t *testing.T) {
	t.Parallel()
	service := capabilityService(t, nil)
	for _, role := range []string{readOnly, writing} {
		if _, err := service.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeCopilot, Role: role, Model: "gpt-6.2-sol"}); err != nil {
			t.Errorf("a %s Copilot worker was refused: %v", role, err)
		}
	}
	verify := true
	preview, err := service.PreviewWorkerStart(WorkerStartOptions{
		Role: writing,
		Reviewer: ReviewerOptions{
			Runtime: RuntimeCopilot, VerifyFindings: &verify,
			Verifier: &VerifierSpec{Runtime: RuntimeCopilot},
		},
	})
	if err != nil || preview.Reviewer.Runtime != RuntimeCopilot ||
		preview.Reviewer.Verifier == nil || preview.Reviewer.Verifier.Runtime != RuntimeCopilot {
		t.Errorf("preview with a Copilot reviewer and verifier = %+v, %v", preview.Reviewer, err)
	}
}
