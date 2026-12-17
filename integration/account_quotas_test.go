package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// noCopilotOnPath puts a copilot program that fails at once before the real
// one, so no test reaches a Copilot account.
func noCopilotOnPath(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "copilot"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func quotaSource(report core.AccountQuotaReport, name string) core.AccountQuotaSource {
	for _, source := range report.Sources {
		if source.Source == name {
			return source
		}
	}
	return core.AccountQuotaSource{}
}

func codexUsed(report core.AccountQuotaReport) float64 {
	for _, limit := range quotaSource(report, core.QuotaSourceCodex).Limits {
		if limit.Name == "primary" && limit.UsedPercent != nil {
			return *limit.UsedPercent
		}
	}
	return 0
}

func readCount(t *testing.T, calls string) int {
	t.Helper()
	content, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(content), "\n")
}

// Before any Codex session, account_quotas reads the limits once with a short
// App Server, and a second call within five minutes starts none. While a
// Codex session is open, its limits are read again every interval and the
// values change without a restart. Once the session is gone nothing reads
// within five minutes of the last read: no codex process starts and the last
// values show with their age.
func TestCodexLimitsChangeWhileASessionIsOpenAndStopWhenItCloses(t *testing.T) {
	noCopilotOnPath(t)
	calls := filepath.Join(t.TempDir(), "limit-calls")
	t.Setenv("BETTER_ORCHESTRATOR_TEST_RATE_LIMITS", calls)
	t.Setenv("BETTER_ORCHESTRATOR_PLAN_LIMITS_REFRESH", "300ms")
	h := newSessionFixture(t)
	session := connectSession(h, "quotas")

	short := mcpJSON[core.AccountQuotaReport](h, session, "account_quotas", struct{}{})
	if source := quotaSource(short, core.QuotaSourceCodex); source.Status != core.QuotaAvailable || codexUsed(short) != 30 || readCount(t, calls) != 1 {
		t.Fatalf("before any Codex session: %+v", source)
	}
	mcpJSON[core.AccountQuotaReport](h, session, "account_quotas", struct{}{})
	if reads := readCount(t, calls); reads != 1 {
		t.Fatalf("a second call within five minutes read %d times in all", reads)
	}

	receipt := mcpJSON[testReceipt](h, session, "start_worker", map[string]any{"repository": h.repo, "task": independent})
	if reply := mcpJSON[testRequest](h, session, "wait_for_reply", map[string]any{"request_id": receipt.RequestID}); reply.Status != "completed" {
		t.Fatalf("worker request = %+v", reply)
	}
	first := mcpJSON[core.AccountQuotaReport](h, session, "account_quotas", struct{}{})
	if codexUsed(first) < 30 {
		t.Fatalf("after the first read: %+v", quotaSource(first, core.QuotaSourceCodex))
	}

	var later core.AccountQuotaReport
	pollUntil(t, func() bool {
		later = mcpJSON[core.AccountQuotaReport](h, session, "account_quotas", struct{}{})
		return codexUsed(later) > codexUsed(first)
	})
	if source := quotaSource(later, core.QuotaSourceCodex); source.Status != core.QuotaAvailable || source.ReadAt.IsZero() {
		t.Errorf("re-read values = %+v", source)
	}

	mcpJSON[map[string]any](h, session, "close_worker", map[string]any{"worker_id": receipt.WorkerID})
	time.Sleep(time.Second)
	settled := readCount(t, calls)
	time.Sleep(time.Second)
	if now := readCount(t, calls); now != settled {
		t.Fatalf("reads went from %d to %d with no Codex session open", settled, now)
	}

	closed := mcpJSON[core.AccountQuotaReport](h, session, "account_quotas", struct{}{})
	source := quotaSource(closed, core.QuotaSourceCodex)
	if codexUsed(closed) < codexUsed(later) || source.Status != core.QuotaStale || source.ReadAt.IsZero() || source.AgeSeconds < 1 ||
		!strings.Contains(source.Reason, "while a Codex session is open") {
		t.Errorf("after the session closed: %+v", source)
	}
}

// Another service of the state root shows what a service read, also after
// that service has stopped; the CLI reaches the shared service, which reads
// the same file.
func TestPrivateSessionShowsValuesAnotherServiceRead(t *testing.T) {
	noCopilotOnPath(t)
	t.Setenv("BETTER_ORCHESTRATOR_TEST_RATE_LIMITS", filepath.Join(t.TempDir(), "limit-calls"))
	h := newSessionFixture(t)
	reader := connectSession(h, "reader", "--session", "quota-reader")
	receipt := mcpJSON[testReceipt](h, reader, "start_worker", map[string]any{"repository": h.repo, "task": independent})
	if reply := mcpJSON[testRequest](h, reader, "wait_for_reply", map[string]any{"request_id": receipt.RequestID}); reply.Status != "completed" {
		t.Fatalf("worker request = %+v", reply)
	}
	if codexUsed(mcpJSON[core.AccountQuotaReport](h, reader, "account_quotas", struct{}{})) != 30 {
		t.Fatal("the reading session does not show its own read")
	}
	if err := reader.Close(); err != nil {
		t.Logf("closing the reading session: %v", err)
	}

	other := connectSession(h, "other", "--session", "quota-other")
	viaOther := mcpJSON[core.AccountQuotaReport](h, other, "account_quotas", struct{}{})
	viaCLI := cliJSON[core.AccountQuotaReport](h, "quotas")

	for name, report := range map[string]core.AccountQuotaReport{"private session": viaOther, "CLI": viaCLI} {
		source := quotaSource(report, core.QuotaSourceCodex)
		if codexUsed(report) != 30 || source.ReadAt.IsZero() || source.PlanType != "plus" {
			t.Errorf("%s shows %+v", name, source)
		}
		if claude := quotaSource(report, core.QuotaSourceClaude); claude.Status != core.QuotaNoData || !strings.Contains(claude.Reason, "no Claude Code worker has run") {
			t.Errorf("%s shows Claude as %+v", name, claude)
		}
		if copilot := quotaSource(report, core.QuotaSourceCopilot); copilot.Status != core.QuotaNoData || copilot.Reason == "" {
			t.Errorf("%s shows Copilot as %+v", name, copilot)
		}
	}
}
