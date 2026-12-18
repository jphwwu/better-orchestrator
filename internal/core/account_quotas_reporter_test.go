package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func quotaServiceWithReporter(t *testing.T, content string, mode os.FileMode) *Service {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode-quota.json")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	service := quotaService(t, t.TempDir())
	service.providerQuotaPath = path

	return service
}

func reporterFile(readAt time.Time, remaining string) string {
	return `[{"provider":"openai","credential_id":"opaque-connection-id","billing_mode":"chatgpt_plan","reported_at":"` + readAt.Format(time.RFC3339) +
		`","windows":[{"duration_minutes":300,"remaining_percent":` + remaining + `,"resets_at":"` + quotaClock.Add(2*time.Hour).Format(time.RFC3339) + `"}]}]`
}

func TestAccountQuotasListsTheOpenCodeReporterWithoutItsConnectionID(t *testing.T) {
	t.Parallel()
	service := quotaServiceWithReporter(t, reporterFile(quotaClock.Add(-time.Minute), "70"), 0600)

	report := reportOf(t, service)

	reporter := sourceOf(t, report, "opencode-reporter")
	limit := limitOf(t, reporter, "openai chatgpt_plan 300m")
	if reporter.Status != "available" || limit.Provider != "openai" || limit.BillingMode != "chatgpt_plan" ||
		limit.UsedPercent == nil || *limit.UsedPercent != 30 || limit.RemainingPercent == nil || *limit.RemainingPercent != 70 ||
		limit.DurationMinutes != 300 || !limit.ReadAt.Equal(quotaClock.Add(-time.Minute)) || !limit.ResetsAt.Equal(quotaClock.Add(2*time.Hour)) {
		t.Errorf("reporter = %+v", reporter)
	}
	encoded, _ := json.Marshal(report)
	if strings.Contains(string(encoded), "opaque-connection-id") {
		t.Errorf("the report carries the connection ID: %s", encoded)
	}
}

func TestOpenCodeReporterWithoutAFileSaysItIsOptional(t *testing.T) {
	t.Parallel()
	reporter := sourceOf(t, reportOf(t, quotaServiceWithReporter(t, "", 0600)), "opencode-reporter")

	if reporter.Status != "no-data" || !strings.Contains(reporter.Reason, "opencode-quota.json") || !strings.Contains(reporter.Reason, "optional") {
		t.Errorf("reporter = %+v", reporter)
	}
}

func TestOpenCodeReporterReadLongAgoIsStale(t *testing.T) {
	t.Parallel()
	service := quotaServiceWithReporter(t, reporterFile(quotaClock.Add(-time.Hour), "70"), 0600)

	reporter := sourceOf(t, reportOf(t, service), "opencode-reporter")

	if reporter.Status != "stale" || len(reporter.Limits) != 1 || !reporter.Limits[0].Stale || reporter.ReadAt.IsZero() {
		t.Errorf("reporter = %+v", reporter)
	}
}

func TestOpenCodeReporterIgnoresAnInvalidEntryWithANote(t *testing.T) {
	t.Parallel()
	service := quotaServiceWithReporter(t, reporterFile(quotaClock.Add(-time.Minute), "170"), 0600)

	report := reportOf(t, service)

	reporter := sourceOf(t, report, "opencode-reporter")
	if reporter.Status != "no-data" || len(report.Notes) == 0 || !strings.Contains(strings.Join(report.Notes, " "), "opencode-quota.json") {
		t.Errorf("reporter = %+v, notes = %v", reporter, report.Notes)
	}
}

func TestOpenCodeReporterFileOthersCanWriteIsNotRead(t *testing.T) {
	t.Parallel()
	service := quotaServiceWithReporter(t, reporterFile(quotaClock.Add(-time.Minute), "70"), 0644)

	reporter := sourceOf(t, reportOf(t, service), "opencode-reporter")

	if reporter.Status != "no-data" || !strings.Contains(reporter.Reason, "0600") {
		t.Errorf("reporter = %+v", reporter)
	}
}
