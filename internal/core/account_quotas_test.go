package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/claudecode"
	"github.com/jphwwu/better-orchestrator/internal/codex"
)

var quotaClock = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// quotaService starts a service of the state root, with its own state
// directory, a fixed clock and the shared plan-limits file.
func quotaService(t *testing.T, root string) *Service {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	service, err := NewService(ctx, t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	service.SetPlanLimitsFile(filepath.Join(root, PlanLimitsFileName))
	service.now = func() time.Time { return quotaClock }
	return service
}

func reportOf(t *testing.T, service *Service) AccountQuotaReport {
	t.Helper()
	report, err := service.AccountQuotas(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func sourceOf(t *testing.T, report AccountQuotaReport, name string) AccountQuotaSource {
	t.Helper()
	for _, source := range report.Sources {
		if source.Source == name {
			return source
		}
	}
	t.Fatalf("no source %q in %+v", name, report)
	return AccountQuotaSource{}
}

func limitOf(t *testing.T, source AccountQuotaSource, name string) AccountQuotaLimit {
	t.Helper()
	for _, limit := range source.Limits {
		if limit.Name == name {
			return limit
		}
	}
	t.Fatalf("no limit %q in %+v", name, source)
	return AccountQuotaLimit{}
}

func codexLimits(used int, resetsIn time.Duration) codex.PlanLimits {
	return codex.PlanLimits{PlanType: "plus", Primary: &codex.RateLimitWindow{
		UsedPercent: used, DurationMins: 300, ResetsAt: quotaClock.Add(resetsIn).Unix(),
	}}
}

func readPlanLimitsFile(t *testing.T, root string) map[string]json.RawMessage {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(root, PlanLimitsFileName))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(content, &document); err != nil {
		t.Fatalf("the file is not valid JSON: %v\n%s", err, content)
	}
	return document
}

func TestAccountQuotasListsEverySourceAndSaysWhyOneHasNoData(t *testing.T) {
	t.Parallel()
	report := reportOf(t, quotaService(t, t.TempDir()))

	var names []string
	for _, source := range report.Sources {
		names = append(names, source.Source)
		if source.Status != "no-data" || source.Reason == "" {
			t.Errorf("%s = %+v, want no-data with a reason", source.Source, source)
		}
	}
	if strings.Join(names, ",") != "codex,claude-code,copilot,opencode-go,openrouter,opencode-reporter" {
		t.Errorf("sources = %v", names)
	}
	if got := sourceOf(t, report, "claude-code").Reason; !strings.Contains(got, "no Claude Code worker has run") {
		t.Errorf("claude reason = %q", got)
	}
}

func TestAccountQuotasShowsCodexLimitsWithUsedShareResetAndReadTime(t *testing.T) {
	t.Parallel()
	service := quotaService(t, t.TempDir())
	service.recordPlanLimits(codexLimits(30, 2*time.Hour), false)

	source := sourceOf(t, reportOf(t, service), "codex")

	primary := limitOf(t, source, "primary")
	if source.Status != "available" || source.PlanType != "plus" || primary.UsedPercent == nil || *primary.UsedPercent != 30 ||
		primary.DurationMinutes != 300 || !primary.ResetsAt.Equal(quotaClock.Add(2*time.Hour)) || primary.ReadAt.IsZero() {
		t.Errorf("codex = %+v", source)
	}
}

func TestCodexLimitsReadLongAgoShowAsStaleWithTheirAge(t *testing.T) {
	t.Parallel()
	service := quotaService(t, t.TempDir())
	service.recordPlanLimits(codexLimits(30, 2*time.Hour), false)
	service.now = func() time.Time { return quotaClock.Add(3 * time.Hour) }

	source := sourceOf(t, reportOf(t, service), "codex")

	if source.Status != "stale" || !strings.Contains(source.Reason, "only while a Codex session is open") || source.AgeSeconds < 3*3600 {
		t.Errorf("codex = %+v", source)
	}
}

func TestServicesOfOneStateRootShowTheValuesTheOtherRead(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	reader, other := quotaService(t, root), quotaService(t, root)
	reader.recordPlanLimits(codexLimits(30, 2*time.Hour), false)
	reader.recordClaudePlanLimits(claudecode.PlanLimits{claudecode.FiveHour: {Status: claudecode.Allowed, Utilization: ptr(0.4), ResetsAt: quotaClock.Add(time.Hour).Unix()}})

	report := reportOf(t, other)

	if used := limitOf(t, sourceOf(t, report, "codex"), "primary").UsedPercent; used == nil || *used != 30 {
		t.Errorf("codex used = %v", used)
	}
	if used := limitOf(t, sourceOf(t, report, "claude-code"), "five_hour").UsedPercent; used == nil || *used != 40 {
		t.Errorf("claude used = %v", used)
	}
}

func TestValuesSurviveAServiceRestartWithTheirReadTime(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	quotaService(t, root).recordPlanLimits(codexLimits(30, 2*time.Hour), false)

	restarted := quotaService(t, root)
	if restarted.Snapshot().PlanLimits != nil {
		t.Fatal("the snapshot of the TUI must stay empty after a restart")
	}
	primary := limitOf(t, sourceOf(t, reportOf(t, restarted), "codex"), "primary")

	if primary.UsedPercent == nil || *primary.UsedPercent != 30 || primary.ReadAt.IsZero() {
		t.Errorf("primary = %+v", primary)
	}
}
