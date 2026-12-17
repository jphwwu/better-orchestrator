package quotaview

import (
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func ptr[T any](value T) *T { return &value }

func sampleReport() core.AccountQuotaReport {
	return core.AccountQuotaReport{AsOf: now, Sources: []core.AccountQuotaSource{
		{Source: core.QuotaSourceCodex, Status: core.QuotaAvailable, AgeSeconds: 120, ReadAt: now.Add(-2 * time.Minute), Limits: []core.AccountQuotaLimit{
			{Name: "primary", UsedPercent: ptr(30.0), ResetsAt: now.Add(3 * time.Hour), ReadAt: now.Add(-2 * time.Minute), AgeSeconds: 120},
			{Name: "credits", Balance: "12.5", HasCredits: ptr(true), ReadAt: now, AgeSeconds: 30},
		}},
		{Source: core.QuotaSourceClaude, Status: core.QuotaStale, Reason: "no Claude Code worker reported", Limits: []core.AccountQuotaLimit{
			{Name: "five_hour", UsedPercent: ptr(40.0), ResetsAt: now.Add(-time.Hour), Stale: true, StaleReason: "the window reset after the limit was read",
				ReadAt: now.Add(-5 * time.Hour), AgeSeconds: 5 * 3600},
		}},
		{Source: core.QuotaSourceCopilot, Status: core.QuotaAvailable, Reason: "unverified for paid plans", Limits: []core.AccountQuotaLimit{
			{Name: "chat", Remaining: ptr(195.0), Entitled: ptr(200.0), Unit: "requests", ReadAt: now, AgeSeconds: 60},
		}},
		{Source: core.QuotaSourceOpenRouter, Status: core.QuotaAvailable, Limits: []core.AccountQuotaLimit{
			{Name: "account credits", RemainingUSD: ptr(7.75), LimitUSD: ptr(50.0), ReadAt: now, AgeSeconds: 10},
			{Name: "key limit", RemainingUSD: ptr(7.5), LimitUSD: ptr(20.0), ResetPeriod: "monthly", ResetsAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), ReadAt: now},
		}},
		{Source: core.QuotaSourceOpenCodeGo, Status: core.QuotaNoData, Reason: "no data: no key set up: store the OpenCode Go API key in the macOS Keychain with: better-orchestrator quotas set-key opencode-go"},
	}}
}

func groupOf(t *testing.T, groups []Group, source string) Group {
	t.Helper()
	for _, group := range groups {
		if group.Source == source {
			return group
		}
	}
	t.Fatalf("no group %s", source)
	return Group{}
}

func TestGroupsShowLeftResetInLocalTimeAgeAndStatus(t *testing.T) {
	berlin := time.FixedZone("CET", 3600)

	groups := Groups(sampleReport(), now, berlin)

	codex := groupOf(t, groups, core.QuotaSourceCodex)
	if row := codex.Rows[0]; row.Left != "70% left" || row.Reset != "16:00" || row.Age != "2m" || row.Status != core.QuotaAvailable {
		t.Errorf("codex primary = %+v", row)
	}
	if row := codex.Rows[1]; row.Left != "balance 12.5" || row.Age != "<1m" {
		t.Errorf("codex credits = %+v", row)
	}
	claude := groupOf(t, groups, core.QuotaSourceClaude)
	if row := claude.Rows[0]; row.Status != core.QuotaStale || row.Reason == "" || row.Age != "5h 0m" || row.Reset != "Thu 17 Dec 12:00" {
		t.Errorf("claude = %+v", row)
	}
	if row := groupOf(t, groups, core.QuotaSourceCopilot).Rows[0]; row.Left != "195 of 200 requests left" {
		t.Errorf("copilot = %+v", row)
	}
	router := groupOf(t, groups, core.QuotaSourceOpenRouter)
	if router.Rows[0].Left != "$7.75 of $50.00 left" || router.Rows[1].Reset != "1 Jan 2027 01:00 (monthly)" {
		t.Errorf("openrouter = %+v", router.Rows)
	}
	if group := groupOf(t, groups, core.QuotaSourceOpenCodeGo); group.Status != core.QuotaNoData || !strings.Contains(group.Reason, "no key set up") {
		t.Errorf("opencode-go = %+v", group)
	}
}

// An older service sends fewer sources; the view lists them with the hint to
// update the service instead of leaving them out.
func TestSourcesAnOlderServiceDoesNotSendSayToUpdateIt(t *testing.T) {
	groups := Groups(sampleReport(), now, time.UTC)

	reporter := groupOf(t, groups, core.QuotaSourceReporter)
	if reporter.Status != core.QuotaNoData || reporter.Reason != UpdateServiceReason {
		t.Errorf("reporter = %+v", reporter)
	}
	if len(groups) != len(core.QuotaSources) {
		t.Errorf("groups = %d", len(groups))
	}
	if groups[0].Source != core.QuotaSourceCodex || groups[3].Source != core.QuotaSourceOpenCodeGo {
		t.Errorf("order = %v", groups)
	}
}

func TestWriteTableAlignsTheColumnsAndIndentsTheReasons(t *testing.T) {
	var out strings.Builder

	if err := WriteTable(&out, Groups(sampleReport(), now, time.UTC)); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(out.String(), "\n")
	if !strings.HasPrefix(lines[0], "PROVIDER") || !strings.Contains(lines[0], "STATUS") {
		t.Fatalf("header = %q", lines[0])
	}
	column := strings.Index(lines[0], "LEFT")
	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "Codex ") && strings.Index(line, "70% left") != column {
			t.Errorf("misaligned: %q", line)
		}
	}
	for _, want := range []string{"    five_hour: the window reset after the limit was read", "    no data: no key set up", "OpenCode reporter", UpdateServiceReason} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the table lacks %q:\n%s", want, out.String())
		}
	}
}
