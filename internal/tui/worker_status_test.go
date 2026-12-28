package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

func TestCopilotWorkerDetailsShowCreditsAndSessionCap(t *testing.T) {
	m := flatTestModel(150, 30)
	w := &m.data.Workers[0]
	w.Runtime = core.RuntimeCopilot
	nano := int64(430_000_000)
	w.LatestRequestCost = &core.CostRecord{Credits: &worker.Credits{NanoAIU: &nano, State: worker.CreditsExact, Measured: true}}
	w.CreditCap = &core.CreditCapStatus{Summary: "16.11/30 credits used"}
	w.ModelCall = &core.ModelCallStatus{Summary: "model call open for 4 min"}
	text := strings.Join(screen(shortcut(m, tea.KeyCtrlE)), "\n")
	for _, want := range []string{"0.43 credits (measured)", "16.11/30 credits used", "model call open for 4 min"} {
		if !strings.Contains(text, want) {
			t.Errorf("worker detail lacks %q:\n%s", want, text)
		}
	}
}

func TestWorkerDetailViewShowsEveryNumberOfTheOldHeader(t *testing.T) {
	for _, width := range []int{150, 80, 50} {
		m := flatTestModel(width, 30)
		m.data.Workers[0].Usage = exampleWorkerUsage()
		m = shortcut(m, tea.KeyCtrlE)

		lines := screen(m)
		text := strings.Join(lines, "\n")
		for _, want := range []string{
			"gpt-6.2-sol → gpt-6.2-astra", "Reasoning medium", "Latest 42000 tokens",
			"Lifetime 480000 tokens", "! Context 84% [████████░░]", "18000 cached", "500 cache write",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%d columns: detail view lacks %q:\n%s", width, want, text)
			}
		}

		if width == 150 {
			for _, want := range []string{
				"Latest · 40000 in · 18000 cached · 2000 out · 700 reasoning · 500 cache write",
				"Lifetime · 462000 in · 148000 cached · 18000 out · 6200 reasoning · 1800 cache write",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%d columns: detail view lacks %q:\n%s", width, want, text)
				}
			}
		}

		if len(lines) != 30 {
			t.Errorf("%d columns: got %d rows, want 30", width, len(lines))
		}
		for _, line := range lines {
			if lineWidth := lipgloss.Width(line); lineWidth > width {
				t.Errorf("%d columns: screen line has width %d: %q", width, lineWidth, line)
			}
		}
	}
}

func TestWorkerContextWarningFollowsSettingsWithoutColor(t *testing.T) {
	m := testModel(80, 24)
	m.data.Workers[0].Usage = exampleWorkerUsage()

	for _, threshold := range []int{84, 85, 0} {
		m.settings = &local.TUISettings{ContextWarningThreshold: threshold}

		details := shortcut(m, tea.KeyCtrlE)
		text := strings.Join(screen(details), "\n")
		if warned := strings.Contains(text, "! Context 84%"); warned != (threshold == 84) {
			t.Errorf("threshold %d: detail warning = %t", threshold, warned)
		}
	}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	next, _ = next.Update(tea.KeyMsg{Type: tea.KeyCtrlE})
	text := strings.Join(screen(next.(model)), "\n")
	if !strings.Contains(text, "Model and reasoning · default") || strings.Contains(text, "Lifetime ") {
		t.Fatalf("worker without usage shows the wrong detail view:\n%s", text)
	}
}

func TestWorkerProfileIsVisibleWithEffectiveSettings(t *testing.T) {
	m := testModel(80, 24)
	worker := &m.data.Workers[0]
	worker.Profile = "reviewer"
	worker.Kind = "reviewer"
	worker.Role = "read-only"
	worker.Usage = exampleWorkerUsage()

	text := strings.Join(screen(shortcut(m, tea.KeyCtrlE)), "\n")
	for _, want := range []string{"Profile reviewer · read-only", "gpt-6.2-astra", "Reasoning medium"} {
		if !strings.Contains(text, want) {
			t.Errorf("worker status lacks %q:\n%s", want, text)
		}
	}
}

func TestWorkerElapsedTimeUsesTheActiveRequest(t *testing.T) {
	m := testModel(120, 30)
	m.data.Workers[0].Status = "awaiting approval"
	started := m.data.Requests["r1"]
	started.Status, started.StartedAt = "working", time.Now().Add(-48*time.Hour)
	m.data.Requests["r1"] = started

	text := strings.Join(screen(shortcut(m, tea.KeyCtrlE)), "\n")
	if !strings.Contains(text, "Elapsed 2d 0h") {
		t.Fatalf("active request behind a queued request lacks elapsed time:\n%s", text)
	}

	started.Status = "completed"
	m.data.Requests["r1"] = started
	if text := strings.Join(screen(shortcut(m, tea.KeyCtrlE)), "\n"); strings.Contains(text, "Elapsed ") {
		t.Fatalf("completed request still shows elapsed time:\n%s", text)
	}
}

func exampleWorkerUsage() *core.WorkerUsage {
	percent := 84.0
	return &core.WorkerUsage{
		RequestedModel: "gpt-6.2-sol",
		EffectiveModel: "gpt-6.2-astra",
		Latest: &core.TokenCounts{
			TotalTokens: 42000, InputTokens: 40000, CachedInputTokens: 18000,
			CacheWriteInputTokens: 500, OutputTokens: 2000, ReasoningOutputTokens: 700,
		},
		Total: core.TokenCounts{
			TotalTokens: 480000, InputTokens: 462000, CachedInputTokens: 148000,
			CacheWriteInputTokens: 1800, OutputTokens: 18000, ReasoningOutputTokens: 6200,
		},
		ContextWindow: 50000, ContextPercent: &percent,
	}
}

func TestOpenCodeWorkerShowsTheReasoningEffortOpenCodeConfirmed(t *testing.T) {
	m := testModel(100, 24)
	worker := &m.data.Workers[0]
	worker.Runtime, worker.Provider, worker.EffectiveModel = core.RuntimeOpenCode, "github-copilot", "gpt-5.6-luna"
	worker.Model, worker.Effort = "github-copilot/gpt-5.6-luna", "high"
	worker.Usage = &core.WorkerUsage{
		RequestedModel: "github-copilot/gpt-5.6-luna", EffectiveModel: "github-copilot/gpt-5.6-luna",
		VerifiedModel: "github-copilot/gpt-5.6-luna", EffectiveEffort: "medium",
	}

	text := strings.Join(screen(shortcut(m, tea.KeyCtrlE)), "\n")
	for _, want := range []string{"OpenCode · github-copilot · gpt-5.6-luna", "Reasoning medium"} {
		if !strings.Contains(text, want) {
			t.Errorf("worker status lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "→") {
		t.Errorf("a confirmed model shows as a reroute:\n%s", text)
	}

	// Without a confirmed effort the requested one is not shown as applied.
	worker.Usage = nil
	text = strings.Join(screen(shortcut(m, tea.KeyCtrlE)), "\n")
	if strings.Contains(text, "Reasoning") {
		t.Errorf("an unconfirmed effort is shown as applied:\n%s", text)
	}
}

func TestOpenCodeAccountQuotaFollowsWorkerSelectionOnNarrowTerminals(t *testing.T) {
	now := time.Now()
	reset := now.Add(2 * time.Hour)
	m := testModel(36, 24)
	plan, api := &m.data.Workers[0], &m.data.Workers[1]
	plan.Runtime, plan.Provider, plan.EffectiveModel = core.RuntimeOpenCode, "openai", "reviewer"
	api.Runtime, api.Provider, api.EffectiveModel = core.RuntimeOpenCode, "openai", "reviewer"
	plan.BillingMode, api.BillingMode = "chatgpt_plan", "api"
	plan.Usage = exampleWorkerUsage()
	plan.Usage.RequestedModel, plan.Usage.EffectiveModel = "", ""
	plan.AccountQuota = &core.AccountQuota{
		Status: "available", ReportedAt: now,
		Windows: []core.QuotaWindow{{DurationMinutes: 300, Remaining: 61, ResetsAt: reset}},
	}
	api.AccountQuota = &core.AccountQuota{
		Status: "stale", ReportedAt: now.Add(-time.Hour),
		Windows: []core.QuotaWindow{{DurationMinutes: 60, Remaining: 27, ResetsAt: reset}},
	}

	m = shortcut(m, tea.KeyCtrlE)
	text := strings.Join(screen(m), "\n")
	for _, want := range []string{"OpenCode", "openai", "reviewer", "ChatGPT plan", "61% left", reset.Format("15:04"), "Latest 42000 tokens"} {
		if !strings.Contains(text, want) {
			t.Fatalf("selected plan account lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "27% left") {
		t.Fatalf("selected plan account shows the API account's quota:\n%s", text)
	}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = shortcut(next.(model), tea.KeyCtrlE)
	text = strings.Join(screen(m), "\n")
	for _, want := range []string{"Billing API", "27% left", "stale", "1h old"} {
		if !strings.Contains(text, want) {
			t.Fatalf("selected API account lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "61% left") || strings.Contains(text, "Latest 42000 tokens") {
		t.Fatalf("selected API account shows another worker's usage or quota:\n%s", text)
	}

	m.data.Workers[m.selected].AccountQuota = &core.AccountQuota{Status: "unavailable"}
	m.data.Workers[m.selected].BillingMode = "unknown"
	text = strings.Join(screen(m), "\n")
	if !strings.Contains(text, "Billing unknown") || !strings.Contains(text, "Quota unavailable") {
		t.Fatalf("missing data was not disclosed:\n%s", text)
	}
}

func TestWorkerStatusShowsCopilotBillingPath(t *testing.T) {
	m := testModel(36, 24)
	copilot := &m.data.Workers[0]
	copilot.Runtime, copilot.Provider, copilot.EffectiveModel = core.RuntimeOpenCode, "github-copilot", "gpt-5"
	copilot.BillingMode = "copilot_ai_credits"

	m = shortcut(m, tea.KeyCtrlE)
	text := strings.Join(screen(m), "\n")
	if !strings.Contains(text, "Copilot AI credits") || strings.Contains(text, "% left") {
		t.Fatalf("copilot billing path missing or quota invented:\n%s", text)
	}
}

func TestWorkerStatusShowsCopilotCreditsQuota(t *testing.T) {
	reset := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		quota *core.AccountQuota
		want  string
	}{
		"remaining": {&core.AccountQuota{Status: "available", ReportedAt: time.Now(),
			Windows: []core.QuotaWindow{{Remaining: 62, ResetsAt: reset}}}, "Quota 62% left · reset " + reset.In(time.Local).Format("Jan 2 15:04")},
		"unlimited": {&core.AccountQuota{Status: "available", ReportedAt: time.Now(), Unlimited: true}, "Quota unlimited"},
	} {
		m := testModel(60, 24)
		copilot := &m.data.Workers[0]
		copilot.Runtime, copilot.Provider, copilot.EffectiveModel = core.RuntimeOpenCode, "github-copilot", "gpt-5"
		copilot.BillingMode, copilot.AccountQuota = "copilot_ai_credits", test.quota

		text := strings.Join(screen(shortcut(m, tea.KeyCtrlE)), "\n")
		if !strings.Contains(text, "Billing Copilot AI credits") || !strings.Contains(text, test.want) {
			t.Errorf("%s: worker details lack %q:\n%s", name, test.want, text)
		}
	}
}

func TestWorkerStatusShowsNoQuotaLineForACopilotWorkerWithoutOne(t *testing.T) {
	m := testModel(60, 24)
	copilot := &m.data.Workers[0]
	copilot.Runtime, copilot.Provider, copilot.EffectiveModel = core.RuntimeOpenCode, "github-copilot", "gpt-5"
	copilot.BillingMode, copilot.AccountQuota = "copilot_ai_credits", nil

	text := strings.Join(screen(shortcut(m, tea.KeyCtrlE)), "\n")
	if !strings.Contains(text, "Billing Copilot AI credits") || strings.Contains(text, "Quota") {
		t.Fatalf("a Copilot worker without a quota shows a quota line:\n%s", text)
	}
}

func TestOpenCodeGoWorkerDetailsExplainPlanUsage(t *testing.T) {
	for _, width := range []int{36, 80, 120} {
		m := testModel(width, 32)
		reader := &fakeQuotaReader{report: quotaReport()}
		m.quotaReader = reader
		w := &m.data.Workers[0]
		w.Runtime, w.Provider, w.BillingMode = core.RuntimeOpenCode, "opencode-go", "unknown"
		w.AccountQuota = &core.AccountQuota{Status: "unavailable"}
		m = shortcut(m, tea.KeyCtrlE)
		body := strings.ReplaceAll(strings.Join(screen(m), " "), "│", " ")
		text := strings.Join(strings.Fields(body), " ")
		for _, want := range []string{"Billing unknown", "OpenCode Go", "Ctrl+A", "Estimates cannot confirm charges", "$0", "plan quota"} {
			if !strings.Contains(text, want) {
				t.Fatalf("width %d lacks %q: %s", width, want, text)
			}
		}
		if reader.calls != 0 || strings.Contains(text, "% left") {
			t.Fatalf("worker details fetched or attributed plan usage: %s", text)
		}
		m, cmd := pressKeyType(m, tea.KeyCtrlA)
		if m.quotas == nil || cmd == nil {
			t.Fatalf("width %d: Ctrl+A from details did not open account quotas", width)
		}
	}
}

func TestOpenCodeGoWorkerHintNeedsProviderAndUnknownBilling(t *testing.T) {
	for _, tc := range []struct{ provider, billing string }{
		{"opencode", "unknown"}, {"openai", "unknown"}, {"opencode-go", "api"},
	} {
		m := testModel(100, 30)
		w := &m.data.Workers[0]
		w.Runtime, w.Provider, w.BillingMode = core.RuntimeOpenCode, tc.provider, worker.BillingMode(tc.billing)
		w.Model = "opencode-go/glm-5.3"
		text := strings.Join(screen(shortcut(m, tea.KeyCtrlE)), "\n")
		if strings.Contains(text, "OpenCode Go") || strings.Contains(text, "plan quota") {
			t.Fatalf("unrelated worker got Go billing guidance: %s", text)
		}
	}
}
