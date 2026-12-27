package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
)

func TestCodexProjectAccessKeepsReadAndReviewRightsDistinct(t *testing.T) {
	service, _, stop := openStartOptionsService(t, t.TempDir(), false)
	defer stop()
	input := StartInput{ProjectOnly: true, Repository: initStartupTestRepository(t), Role: writing, Task: "blocked", MCPServers: []string{}}
	if _, err := service.Start(input); !errors.Is(err, codex.ErrProjectOnly) {
		t.Fatalf("implicit Codex: %v", err)
	}
	input.Runtime = RuntimeCopilot
	input.Reviewer = ReviewerOptions{Runtime: RuntimeCopilot, VerifyFindings: profilePointer(true), Verifier: &VerifierSpec{Runtime: RuntimeCodex}}
	if _, err := service.PreviewWorkerStart(input.Options()); !errors.Is(err, errProjectReview) {
		t.Fatalf("strict verification: %v", err)
	}
	input.ProjectOnly = false
	input.Runtime = RuntimeCodex
	preview, err := service.PreviewWorkerStart(input.Options())
	if err != nil {
		t.Fatal(err)
	}
	access := preview.AccessReport
	if access == nil || !access.BroadAccess || !strings.Contains(access.Read.Scope, "global instructions") || !strings.Contains(access.Read.Verification, "separate account") || !strings.Contains(access.Review.Scope, "verifier (Codex) can read outside") || !strings.Contains(access.MCP.Scope, "disabled") {
		t.Fatalf("missing rights: %+v", access)
	}
}
