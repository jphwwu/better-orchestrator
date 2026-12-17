package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
)

type fakeQuotaReader struct {
	report core.AccountQuotaReport
	err    error
	calls  int
}

func (f *fakeQuotaReader) AccountQuotas(context.Context) (core.AccountQuotaReport, error) {
	f.calls++
	return f.report, f.err
}

func ptrTo[T any](value T) *T { return &value }

// quotaReport is what a current service answers: every source, one without a
// key.
func quotaReport() core.AccountQuotaReport {
	now := time.Now()
	return core.AccountQuotaReport{AsOf: now, Sources: []core.AccountQuotaSource{
		{Source: core.QuotaSourceCodex, Status: core.QuotaAvailable, Limits: []core.AccountQuotaLimit{
			{Name: "primary", UsedPercent: ptrTo(30.0), ResetsAt: now.Add(2 * time.Hour), ReadAt: now.Add(-2 * time.Minute), AgeSeconds: 120},
		}},
		{Source: core.QuotaSourceClaude, Status: core.QuotaNoData, Reason: "no data: no Claude Code worker has run"},
		{Source: core.QuotaSourceCopilot, Status: core.QuotaAvailable, Reason: "unverified for paid plans", Limits: []core.AccountQuotaLimit{
			{Name: "chat", Remaining: ptrTo(195.0), Entitled: ptrTo(200.0), Unit: "requests", ReadAt: now, AgeSeconds: 60},
		}},
		{Source: core.QuotaSourceOpenCodeGo, Status: core.QuotaNoData,
			Reason: "no data: no key set up: store the OpenCode Go API key in the macOS Keychain with: better-orchestrator quotas set-key opencode-go"},
		{Source: core.QuotaSourceOpenRouter, Status: core.QuotaAvailable, Limits: []core.AccountQuotaLimit{
			{Name: "account credits", RemainingUSD: ptrTo(7.75), LimitUSD: ptrTo(50.0), ReadAt: now, AgeSeconds: 10},
		}},
		{Source: core.QuotaSourceReporter, Status: core.QuotaNoData, Reason: "opencode-quota.json is an optional local reporter"},
	}}
}

// openQuotasByClick clicks the header button and lets the load finish.
func openQuotasByClick(t *testing.T, m model, label string) model {
	t.Helper()
	x, y := find(t, m, label)
	if y != 0 {
		t.Fatalf("%q is not in the header", label)
	}
	next, cmd := m.Update(tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = next.(model)
	if m.quotas == nil || cmd == nil {
		t.Fatalf("the click on %q did not open the Quotas view", label)
	}
	next, _ = m.Update(cmd())
	return next.(model)
}

func TestQuotasHeaderButtonShowsEveryProviderWithLeftResetAgeAndStatus(t *testing.T) {
	m := testModel(140, 40)
	reader := &fakeQuotaReader{report: quotaReport()}
	m.quotaReader = reader

	m = openQuotasByClick(t, m, "quotas")

	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"Account quotas", "Codex · available", "primary", "70% left", "resets ", "read 2m ago",
		"GitHub Copilot", "195 of 200 requests left", "OpenCode Go · no-data", "no key set up", "OpenRouter", "$7.75 of $50.00 left",
		"Claude Code · no-data", "no Claude Code worker has run", "Esc back", "r refresh"} {
		if !strings.Contains(text, want) {
			t.Errorf("the view lacks %q:\n%s", want, text)
		}
	}
	if reader.calls != 1 {
		t.Errorf("the view asked %d times", reader.calls)
	}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if next.(model).quotas != nil {
		t.Error("Esc did not close the view")
	}
}

func TestCtrlAOpensAndClosesTheQuotasView(t *testing.T) {
	m := testModel(120, 30)
	m.quotaReader = &fakeQuotaReader{report: quotaReport()}

	m, cmd := pressKeyType(m, tea.KeyCtrlA)
	if m.quotas == nil || cmd == nil {
		t.Fatal("Ctrl+A did not open the view")
	}
	m, _ = pressKeyType(m, tea.KeyCtrlA)
	if m.quotas != nil {
		t.Fatal("Ctrl+A did not close the view")
	}
}

func TestRefreshAsksTheServiceAgain(t *testing.T) {
	m := testModel(120, 30)
	reader := &fakeQuotaReader{report: quotaReport()}
	m.quotaReader = reader
	m = openQuotasByClick(t, m, "quotas")

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = next.(model)
	if cmd == nil {
		t.Fatal("r did not refresh")
	}
	next, _ = m.Update(cmd())
	if reader.calls != 2 || next.(model).quotas.loading {
		t.Errorf("calls = %d", reader.calls)
	}
}

func TestQuotasViewFitsANarrowTerminalAndOpensWithTheMouse(t *testing.T) {
	m := testModel(54, 30)
	m.quotaReader = &fakeQuotaReader{report: quotaReport()}

	m = openQuotasByClick(t, m, "%")

	lines := screen(m)
	for _, line := range lines {
		if width := lipgloss.Width(line); width > 54 {
			t.Fatalf("%q is %d cells wide", line, width)
		}
	}
	text := strings.Join(lines, "\n")
	for _, want := range []string{"Codex · available", "70% left", "read 2m ago"} {
		if !strings.Contains(text, want) {
			t.Errorf("the narrow view lacks %q:\n%s", want, text)
		}
	}

	// The wheel scrolls to the last provider.
	for range 20 {
		next, _ := m.Update(tea.MouseMsg{X: 5, Y: 5, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
		m = next.(model)
	}
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "OpenCode reporter") {
		t.Errorf("scrolling did not reach the last provider:\n%s", text)
	}
}

// An older service sends fewer sources, or has no route at all: the view
// says to update it instead of breaking.
func TestQuotasViewAgainstAnOlderServiceSaysToUpdateIt(t *testing.T) {
	older := quotaReport()
	older.Sources = append(older.Sources[:3:3], older.Sources[5])
	m := testModel(140, 40)
	m.quotaReader = &fakeQuotaReader{report: older}

	m = openQuotasByClick(t, m, "quotas")

	text := strings.Join(screen(m), "\n")
	if !strings.Contains(text, "OpenCode Go · no-data") || !strings.Contains(text, "update the service") {
		t.Errorf("the view hides the missing sources:\n%s", text)
	}

	m = testModel(140, 40)
	m.quotaReader = &fakeQuotaReader{err: errors.New("the shared service runs an older build; update the service: better-orchestrator update")}
	m = openQuotasByClick(t, m, "quotas")
	if text := strings.Join(screen(m), "\n"); !strings.Contains(text, "update the service") {
		t.Errorf("the view hides the error:\n%s", text)
	}
}

func TestAnotherHeaderButtonLeavesTheQuotasView(t *testing.T) {
	m := testModel(120, 30)
	m.quotaReader = &fakeQuotaReader{report: quotaReport()}
	m = openQuotasByClick(t, m, "quotas")

	x, y := find(t, m, "website")
	m = click(m, x, y)

	if m.quotas != nil || m.current != "b" {
		t.Errorf("quotas = %v, current = %s", m.quotas, m.current)
	}
}

// In a narrow header the quotas button gives way before a session tab does:
// at 50 columns with three sessions it is left out, every tab stays, and
// Ctrl+A still opens the view. Where the tabs fit, the button is back.
func TestQuotasButtonGivesWayBeforeTheSessionTabs(t *testing.T) {
	m := threeSessionModel(50, 24)
	m.quotaReader = &fakeQuotaReader{report: quotaReport()}

	header := screen(m)[0]
	if strings.Contains(header, "%") {
		t.Errorf("the quotas button pushed into a full header:\n%s", header)
	}
	for _, want := range []string{"Sh", "App", "Ret", "inbox", "archive"} {
		if !strings.Contains(header, want) {
			t.Errorf("header lacks %q:\n%s", want, header)
		}
	}
	if opened, cmd := pressKeyType(m, tea.KeyCtrlA); opened.quotas == nil || cmd == nil {
		t.Error("Ctrl+A did not open the view without the button")
	}

	wide := threeSessionModel(120, 24)
	if header := screen(wide)[0]; !strings.Contains(header, "quotas") || !strings.Contains(header, "Ret") {
		t.Errorf("a wide header lacks the quotas button or a tab:\n%s", header)
	}
}
