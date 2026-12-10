package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestReviewPanelShowsIncompleteReviewer(t *testing.T) {
	m := testModel(120, 45)
	request := m.data.Requests["r2"]
	request.Review = &core.Review{
		WriterRequestID: "r2", Status: "incomplete", Revision: core.RequestRevision{Head: "reviewed-head"},
		Reviewers: []core.ReviewerResult{
			{RequestID: "first", Runtime: core.RuntimeCodex, Model: "sol", Focus: "tests", Status: "clean"},
			{RequestID: "second", Runtime: core.RuntimeClaudeCode, Focus: "correctness", Status: "incomplete", Reason: "Reviewer timed out."},
		},
	}
	m.data.Requests["r2"] = request

	const want = `Independent review · incomplete
Reviewed revision reviewed-head
Writer r2
Reviewer 1 · codex · sol · tests · clean
Reviewer 2 · claude-code · default · correctness · incomplete
Reviewer timed out.`
	assertReviewScreen(t, m, want)
	assertReviewScreen(t, shortcut(m, tea.KeyF10), want)
}

func TestReviewPanelShowsVerifiedFindingsAndFoldsRefutedFindings(t *testing.T) {
	m := testModel(120, 45)
	request := m.data.Requests["r2"]
	request.Review = &core.Review{
		WriterRequestID: "r2", Status: "findings", Revision: core.RequestRevision{Head: "reviewed-head"},
		Reviewers: []core.ReviewerResult{
			{RequestID: "first", Runtime: core.RuntimeCodex, Model: "sol", Focus: "tests", Status: "findings"},
			{RequestID: "second", Runtime: core.RuntimeOpenCode, Focus: "correctness", Status: "findings"},
		},
		Verification: &core.FindingVerification{Status: "completed"},
		Findings: []core.ReviewFinding{
			{ReviewerRequestID: "first", File: "main.go", Line: 27, Message: "Handle the error",
				Verification: "confirmed", VerificationReason: "The call can fail."},
			{ReviewerRequestID: "second", File: "config.go", Line: 3, Message: "Check for missing settings",
				Verification: "refuted", VerificationReason: "The defaults cover this."},
		},
	}
	m.data.Requests["r2"] = request

	const want = `Independent review · findings
Reviewed revision reviewed-head
Writer r2
Reviewer 1 · codex · sol · tests · findings
Reviewer 2 · opencode · default · correctness · findings
Finding verification · completed
✓ confirmed · Reviewer 1 · main.go:27 Handle the error
The call can fail.`
	for _, pane := range []struct {
		name string
		view model
	}{{"conversation", m}, {"worktree", shortcut(m, tea.KeyF10)}} {
		t.Run(pane.name, func(t *testing.T) {
			key := m.keys.ctrl("G")
			assertReviewScreen(t, pane.view, want+"\n▸ Refuted (1) · "+key)
			if strings.Contains(strings.Join(screen(pane.view), "\n"), "config.go:3") {
				t.Fatal("refuted finding starts expanded")
			}

			expanded := shortcut(pane.view, tea.KeyCtrlG)
			assertReviewScreen(t, expanded, want+"\n▾ Refuted (1) · "+key+`
✕ refuted · Reviewer 2 · config.go:3 Check for missing settings
The defaults cover this.`)
			assertReviewScreen(t, shortcut(expanded, tea.KeyCtrlG), want+"\n▸ Refuted (1) · "+key)
		})
	}
}

func TestCorrectionRoundsShowTheirOwnPanelsAndVerification(t *testing.T) {
	m := testModel(120, 55)
	original := m.data.Requests["r2"]
	original.Review = &core.Review{
		WriterRequestID: "r2", ReviewerRequestID: "first", Status: "findings",
		Revision:     core.RequestRevision{Head: "original-head"},
		Reviewers:    []core.ReviewerResult{{RequestID: "first", Runtime: core.RuntimeCodex, Model: "sol", Status: "findings"}},
		Verification: &core.FindingVerification{Status: "incomplete", Reason: "The verifier timed out."},
	}
	original.Correction = &core.CorrectionLoop{Round: 1, Limit: 2, StopReason: "no confirmed findings", Rounds: []core.CorrectionRound{
		{WriterRequestID: "r2", ReviewerRequestID: "first"},
		{WriterRequestID: "fix", ReviewerRequestID: "second"},
	}}
	m.data.Requests["r2"] = original
	m.data.Workers[0].RequestIDs = append(m.data.Workers[0].RequestIDs, "fix")
	m.data.Requests["fix"] = core.Request{
		Receipt: core.Receipt{RequestID: "fix", WorkerID: "w1"}, CorrectionRootID: "r2", Status: "completed",
		Review: &core.Review{
			WriterRequestID: "fix", ReviewerRequestID: "second", Status: "clean after verification",
			Revision:     core.RequestRevision{Head: "fixed-head"},
			Reviewers:    []core.ReviewerResult{{RequestID: "second", Runtime: core.RuntimeOpenCode, Focus: "tests", Status: "findings"}},
			Verification: &core.FindingVerification{Status: "completed"},
			Findings: []core.ReviewFinding{{ReviewerRequestID: "second", File: "main.go", Line: 27, Message: "Handle the error",
				Verification: "refuted", VerificationReason: "The error is handled."}},
		},
	}

	for _, pane := range []model{m, shortcut(m, tea.KeyF10)} {
		assertReviewScreen(t, pane, `Independent review · findings
Reviewed revision original-head
Writer r2
Reviewer 1 · codex · sol · general · findings
Finding verification · incomplete
The verifier timed out.`)
		assertReviewScreen(t, pane, `Independent review · clean after verification
Reviewed revision fixed-head
Writer fix
Reviewer 1 · opencode · default · tests · findings
Finding verification · completed
▸ Refuted (1) · `+m.keys.ctrl("G"))
		find(t, pane, "Loop stopped · no confirmed findings")
		if got := strings.Count(strings.Join(screen(pane), "\n"), "Reviewed revision fixed-head"); got != 1 {
			t.Errorf("found %d copies of the final panel, want one", got)
		}
	}

	for _, width := range []int{65, 64, 50} {
		narrow := m
		narrow.width = width
		for _, pane := range []model{narrow, shortcut(narrow, tea.KeyF10)} {
			fitsTheTerminal(t, pane)
			find(t, pane, "The verifier timed out.")
			find(t, pane, "▸ Refuted (1)")
		}
	}
}

func TestCorrectionRoundKeepsItsPanelAfterAStandaloneReview(t *testing.T) {
	m := testModel(120, 45)
	request := m.data.Requests["r2"]
	request.Correction = &core.CorrectionLoop{Limit: 2, StopReason: "clean", Rounds: []core.CorrectionRound{
		{WriterRequestID: "r2", ReviewerRequestID: "first"},
	}}
	request.ReviewHistory = []core.Review{{
		WriterRequestID: "r2", ReviewerRequestID: "first", Status: "clean",
		Revision: core.RequestRevision{Head: "first-head"},
	}}
	request.Review = &core.Review{
		WriterRequestID: "r2", ReviewerRequestID: "second", Status: "clean",
		Revision: core.RequestRevision{Head: "second-head"},
	}
	m.data.Requests["r2"] = request

	for _, pane := range []model{m, shortcut(m, tea.KeyF10)} {
		find(t, pane, "Reviewed revision first-head")
		find(t, pane, "Reviewed revision second-head")
	}
}

func assertReviewScreen(t *testing.T, m model, want string) {
	t.Helper()
	lines := strings.Split(want, "\n")
	x, y := find(t, m, lines[0])

	var got []string
	for _, line := range screen(m)[y:min(y+len(lines), m.height)] {
		got = append(got, strings.TrimSpace(ansi.Cut(line, x, m.width-2)))
	}

	if strings.Join(got, "\n") != want {
		t.Fatalf("review screen:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

func TestFoldKeyIgnoresReviewTextThatLooksLikeARefutedFinding(t *testing.T) {
	m := testModel(120, 45)
	m.sessions[0].info.Shared = true
	request := m.data.Requests["r2"]
	request.Review = &core.Review{WriterRequestID: "r2", Status: "incomplete", Reason: "▸ Refuted (1) is sample text"}
	m.data.Requests["r2"] = request

	for _, pane := range []model{m, shortcut(m, tea.KeyF10)} {
		find(t, pane, request.Review.Reason)
		folded := shortcut(pane, tea.KeyCtrlG)
		if folded.expandedRefuted["w1"] || folded.focusedSection == nil {
			t.Fatal("review text intercepted the section fold key")
		}
	}
}

func TestReviewShowsUnreadBinaryFilesAndOversizedCapture(t *testing.T) {
	m := testModel(120, 45)
	request := m.data.Requests["r2"]
	request.Review = &core.Review{
		WriterRequestID: "r2",
		Status:          "clean",
		BinaryFilesNotRead: []core.ReviewBinaryFile{
			{Path: "docs/images/watch.png", SizeBytes: 240_000, Type: "image/png"},
		},
	}
	m.data.Requests["r2"] = request

	for _, pane := range []model{m, shortcut(m, tea.KeyF10)} {
		find(t, pane, "Independent review · clean")
		find(t, pane, `Binary file not read · "docs/images/watch.png"`)
	}

	request.Review = &core.Review{
		WriterRequestID: "r2",
		Status:          "incomplete",
		CaptureError:    "change too large to review: 11.2 MiB of 8 MiB",
	}
	m.data.Requests["r2"] = request

	for _, pane := range []model{m, shortcut(m, tea.KeyF10)} {
		find(t, pane, "Independent review · incomplete")
		find(t, pane, request.Review.CaptureError)
	}
}

func TestKeyHelpCanFoldRefutedFindings(t *testing.T) {
	m := testModel(120, 80)
	request := m.data.Requests["r2"]
	request.Review = &core.Review{WriterRequestID: "r2", Findings: []core.ReviewFinding{{Verification: "refuted", Message: "Refuted example"}}}
	m.data.Requests["r2"] = request

	m.openHelp()
	x, y := find(t, m, "refuted findings")
	expanded := click(m, x, y)
	find(t, expanded, "Refuted example")
}

func TestReviewPanelSaysWhyFindingsWereNotVerified(t *testing.T) {
	m := testModel(120, 45)
	request := m.data.Requests["r2"]
	finding := core.ReviewFinding{ReviewerRequestID: "first", File: "main.go", Line: 27, Message: "Handle the error"}
	request.Review = &core.Review{
		WriterRequestID: "r2", Status: "incomplete", Revision: core.RequestRevision{Head: "reviewed-head"},
		Reason:      "Missing test fixture",
		NotVerified: "not verified: the review is incomplete (Missing test fixture)",
		Reviewers: []core.ReviewerResult{
			{RequestID: "first", Runtime: core.RuntimeCodex, Focus: "tests", Status: "incomplete", Reason: "Missing test fixture",
				Findings: []core.ReviewFinding{finding}},
		},
		Findings: []core.ReviewFinding{finding},
	}
	m.data.Requests["r2"] = request

	const want = `Independent review · incomplete
Reviewed revision reviewed-head
Writer r2
Reviewer 1 · codex · default · tests · incomplete
Missing test fixture
not verified: the review is incomplete (Missing test fixture)
Reviewer 1 · main.go:27 Handle the error`
	assertReviewScreen(t, m, want)
	assertReviewScreen(t, shortcut(m, tea.KeyF10), want)
}
