package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestBlockedCleanupShowsTheWarningWithoutClaimingACleanCheckout(t *testing.T) {
	const reason = "Local files or executable modes differ from the committed tree"
	const interrupted = "The final check was not recorded. Inspect the branch."
	m := model{width: 160, height: 40, cleanup: &cleanupReview{preview: core.CleanupPreview{
		Path: "/checkout", Head: "abc", Base: "abc", Branch: "worker", Blocked: reason, Pending: interrupted,
	}}}
	lines := strings.Join(m.cleanupLines(), "\n")
	if strings.Contains(lines, "Uncommitted changes: none") || !strings.Contains(lines, reason) || !strings.Contains(lines, interrupted) {
		t.Fatalf("misleading cleanup warning:\n%s", lines)
	}
}

func TestSectionCloseWarnsAboutACheckoutThatOnlyLooksClean(t *testing.T) {
	const reason = "Local files or executable modes differ from the committed tree"
	m := model{}
	warnings := m.sectionCloseWarnings(sectionCloseWorker{
		worker: closeTestWorker("writer", "Writer", "ready"), inspected: true,
		preview: core.CleanupPreview{Head: "abc", Blocked: reason},
	})
	if !strings.Contains(strings.Join(warnings, "\n"), reason) {
		t.Fatalf("section close warnings = %q", warnings)
	}
}

func TestCleanupPreviewNeverInfersCleanFilesFromUnmergedCommits(t *testing.T) {
	const reason = "Local files or executable modes differ from the committed tree"
	preview := core.CleanupPreview{
		Path: "/checkout", Head: "abc", Base: "def", Branch: "worker",
		Blocked: "Checkout has unmerged commits\n" + reason, Unmerged: []string{"abc New commit"},
	}
	m := model{width: 160, height: 40, cleanup: &cleanupReview{preview: preview}}
	text := strings.Join(m.cleanupLines(), "\n")
	if strings.Contains(text, "Uncommitted changes: none") || !strings.Contains(text, reason) || !strings.Contains(text, "abc New commit") {
		t.Errorf("misleading cleanup warning:\n%s", text)
	}
	warnings := m.sectionCloseWarnings(sectionCloseWorker{
		worker: closeTestWorker("writer", "Writer", "ready"), inspected: true, preview: preview,
	})
	if !strings.Contains(strings.Join(warnings, "\n"), reason) {
		t.Errorf("section close warnings = %q", warnings)
	}
}
