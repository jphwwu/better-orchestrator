package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

type fakeQuotas struct {
	calls int
	err   error
}

func (f *fakeQuotas) AccountQuotas(context.Context) (core.AccountQuotaReport, error) {
	f.calls++
	return core.AccountQuotaReport{Sources: []core.AccountQuotaSource{{Source: core.QuotaSourceCodex, Status: core.QuotaNoData, Reason: "none yet"}}}, f.err
}

func TestQuotasPrintsTheServicesReportAsJSON(t *testing.T) {
	source := &fakeQuotas{}
	var out bytes.Buffer

	err := runQuotas(t.Context(), nil, &out, source)

	var printed core.AccountQuotaReport
	if err != nil || json.Unmarshal(out.Bytes(), &printed) != nil || len(printed.Sources) != 1 || printed.Sources[0].Reason != "none yet" {
		t.Fatalf("output = %q, error %v", out.String(), err)
	}
}

func TestQuotasPassesThePlainErrorOfTheService(t *testing.T) {
	var out bytes.Buffer

	err := runQuotas(t.Context(), nil, &out, &fakeQuotas{err: errors.New("update the service")})

	if err == nil || err.Error() != "update the service" || out.Len() != 0 {
		t.Errorf("output %q, error %v", out.String(), err)
	}
}

func TestQuotasRefusesArguments(t *testing.T) {
	for _, args := range [][]string{{"extra"}, {"--nonsense"}} {
		source := &fakeQuotas{}
		if err := runQuotas(t.Context(), args, new(bytes.Buffer), source); err == nil || source.calls != 0 {
			t.Errorf("%v: error %v, calls %d", args, err, source.calls)
		}
	}
}

func TestQuotasTablePrintsALineForEveryProvider(t *testing.T) {
	var out bytes.Buffer

	err := runQuotas(t.Context(), []string{"--table"}, &out, &fakeQuotas{})

	if err != nil || !strings.HasPrefix(out.String(), "PROVIDER") {
		t.Fatalf("output = %q, error %v", out.String(), err)
	}
	for _, want := range []string{"Codex", "none yet", "OpenRouter", "update the service"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the table lacks %q:\n%s", want, out.String())
		}
	}
}

// The statusline reporter writes the rate limits, prints nothing and needs
// no service, also when its input is not what it expects.
func TestReportClaudeWritesTheRateLimitsAndPrintsNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", dir)
	now := time.Now()
	input := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":12,"resets_at":%d}}}`, now.Add(time.Hour).Unix())

	runReportClaude(strings.NewReader(input), now)
	runReportClaude(strings.NewReader("not json"), now.Add(2*time.Minute))
	runReportClaude(strings.NewReader(`{"model":{}}`), now.Add(4*time.Minute))

	content, err := os.ReadFile(filepath.Join(dir, core.PlanLimitsFileName))
	if err != nil || !strings.Contains(string(content), `"five_hour"`) {
		t.Fatalf("plan-limits.json = %s, %v", content, err)
	}
}

func TestReportClaudeIsDispatchedWithoutAService(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BETTER_ORCHESTRATOR_STATE_DIR", dir)

	if err := run(t.Context(), []string{"quotas", "report-claude"}); err != nil {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "coordinator.sock")); err == nil {
		t.Error("report-claude started a service")
	}
}
