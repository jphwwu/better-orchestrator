package tui

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type fakeDismisser struct{ input core.DismissFindingInput }

func (f *fakeDismisser) DismissFinding(_ context.Context, input core.DismissFindingInput) (core.FindingDismissal, error) {
	f.input = input
	return core.FindingDismissal{FindingID: input.FindingID, Reason: input.Reason}, nil
}

func modelWithFindings() model {
	m := testModel(120, 45)
	request := m.data.Requests["r2"]
	request.Review = &core.Review{
		WriterRequestID: "r2", Status: "findings", Revision: core.RequestRevision{Head: "reviewed-head"},
		Reviewers: []core.ReviewerResult{{RequestID: "first", Runtime: core.RuntimeCodex, Model: "sol", Focus: "general", Status: "findings"}},
		Findings: []core.ReviewFinding{
			{ID: "first-1", ReviewerRequestID: "first", File: "view.go", Line: 12, Message: "Use a tab, not a folded section"},
			{ID: "first-2", ReviewerRequestID: "first", File: "view.go", Line: 30, Message: "Handle the empty list"},
		},
	}
	m.data.Requests["r2"] = request
	return m
}

func altD(m model) model {
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}, Alt: true})
	return next.(model)
}

func TestReviewPanelShowsDismissedFindingWithReasonAndSource(t *testing.T) {
	m := modelWithFindings()
	request := m.data.Requests["r2"]
	request.Review.Dismissals = []core.FindingDismissal{{FindingID: "first-1", Reason: "The follow-up asked for a folded section.", DismissedBy: "coordinating agent", ConversationLabel: "Layout"}}
	m.data.Requests["r2"] = request

	assertReviewScreen(t, m, `Independent review · findings
Reviewed revision reviewed-head
Writer r2
Reviewer 1 · codex · sol · general · findings
⊘ dismissed · Reviewer 1 · view.go:12 Use a tab, not a folded section
Dismissed by conversation Layout: The follow-up asked for a folded section.
Reviewer 1 · view.go:30 Handle the empty list`)
}

func TestDismissKeyPicksAFindingAndNeedsAReason(t *testing.T) {
	m := altD(modelWithFindings())
	if m.dismiss == nil || len(m.dismiss.findings) != 2 || m.dismiss.requestID != "r2" {
		t.Fatalf("dismiss dialog = %+v", m.dismiss)
	}
	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"Dismiss review finding", "› view.go:12 Use a tab, not a folded section", "Reason"} {
		if !strings.Contains(text, want) {
			t.Fatalf("dialog lacks %q:\n%s", want, text)
		}
	}

	m = shortcut(m, tea.KeyEnter)
	if m.dismiss == nil || m.dismiss.err == nil || m.dismiss.pending {
		t.Fatalf("dismissed without a reason: %+v", m.dismiss)
	}

	m = shortcut(m, tea.KeyDown)
	m = typeText(m, "Covered by the caller.")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if cmd == nil || !m.dismiss.pending {
		t.Fatalf("Enter did not send the dismissal: %+v", m.dismiss)
	}
	input, err := m.dismiss.input()
	want := core.DismissFindingInput{RequestID: "r2", FindingID: "first-2", Reason: "Covered by the caller."}
	if err != nil || input != want {
		t.Fatalf("dismiss input = %+v, %v", input, err)
	}

	client := &fakeDismisser{}
	result := dismissFinding(t.Context(), client, m.dismiss, input)()
	if client.input != want {
		t.Fatalf("client received %+v", client.input)
	}
	next, _ = m.Update(result)
	if m = next.(model); m.dismiss != nil || m.attentionNotice != "Finding dismissed" {
		t.Fatalf("dialog after dismissal = %+v, notice %q", m.dismiss, m.attentionNotice)
	}
}

func TestDismissKeyWithoutOpenFindingsSaysSo(t *testing.T) {
	m := modelWithFindings()
	request := m.data.Requests["r2"]
	request.Review.Dismissals = []core.FindingDismissal{{FindingID: "first-1"}, {FindingID: "first-2"}}
	m.data.Requests["r2"] = request

	if m = altD(m); m.dismiss != nil || m.attentionNotice != noFindingToDismiss {
		t.Fatalf("dialog = %+v, notice %q", m.dismiss, m.attentionNotice)
	}
}
