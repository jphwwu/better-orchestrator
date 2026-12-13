package core

import (
	"errors"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/copilot"
)

func TestRuntimeStartRefusalOrder(t *testing.T) {
	s := capabilityService(t, nil)
	blank := " "
	for _, test := range []struct {
		name    string
		options WorkerStartOptions
		want    string
	}{
		{"disabled writer before invalid commit", WorkerStartOptions{Runtime: RuntimeCopilot, Role: writing, Commit: "invalid"}, copilotRefusal},
		{"GitHub reads before disabled runtime", WorkerStartOptions{Runtime: RuntimeCopilot, GitHubRead: []string{"owner/repo"}}, "github_read requires Codex, Claude Code or OpenCode"},
		{"OpenCode effort before malformed model", WorkerStartOptions{Runtime: RuntimeOpenCode, Model: "bare", Effort: &blank}, "reasoning effort must not be empty"},
		{"Claude Code explicit effort", WorkerStartOptions{Runtime: RuntimeClaudeCode, Effort: &blank}, "Claude Code uses its configured model and reasoning settings"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := s.PreviewWorkerStart(test.options); err == nil || err.Error() != test.want {
				t.Fatalf("preview error = %v, want %q", err, test.want)
			}
		})
	}

	copilot.EnableForTest(t)
	_, err := s.PreviewWorkerStart(WorkerStartOptions{Runtime: RuntimeCopilot, Role: writing, Model: "provider/model"})
	if !errors.Is(err, copilot.ErrWriters) {
		t.Fatalf("preview error = %v, want ErrWriters before the model check", err)
	}
}
