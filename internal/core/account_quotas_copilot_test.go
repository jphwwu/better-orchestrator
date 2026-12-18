package core

import (
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
)

// recordedPaidPlan is the shape of an account.getQuota answer with the account's
// login next to the quota: the report must never carry it.
const recordedPaidPlan = `{"login":"octocat-the-user","quotaSnapshots":{
	"chat":{"entitlementRequests":200,"usedRequests":5,"remainingPercentage":97.5,"hasQuota":true,"login":"octocat-the-user"},
	"premium_interactions":{"isUnlimitedEntitlement":false,"entitlementRequests":1500,"usedRequests":571.25,"remainingPercentage":61.9,
		"resetDate":"2027-01-01T00:00:00.000Z","hasQuota":true,"tokenBasedBilling":false}}}`

func quotaServiceWithCopilot(t *testing.T, root string, source *quotaSource) *Service {
	t.Helper()
	service := quotaService(t, root)
	service.SetCopilotQuotaSource(source.read)

	return service
}

func TestAccountQuotasShowsCopilotUsedEntitledAndRemainingWithTheSnapshotKey(t *testing.T) {
	t.Parallel()
	source := newQuotaSource()
	parsed, err := copilotquota.Parse([]byte(recordedPaidPlan))
	if err != nil {
		t.Fatal(err)
	}
	source.answer = parsed
	service := quotaServiceWithCopilot(t, t.TempDir(), source)

	report := reportOf(t, service)

	copilot := sourceOf(t, report, "copilot")
	limit := limitOf(t, copilot, "premium_interactions")
	if copilot.Status != "available" || limit.SnapshotKey != "premium_interactions" || limit.Unit != "requests" ||
		limit.Used == nil || *limit.Used != 571.25 || limit.Entitled == nil || *limit.Entitled != 1500 ||
		limit.Remaining == nil || *limit.Remaining != 1500-571.25 || limit.RemainingPercent == nil || *limit.RemainingPercent != 61.9 ||
		!limit.ResetsAt.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) || limit.ReadAt.IsZero() ||
		!strings.Contains(copilot.Reason, "unverified") {
		t.Errorf("copilot = %+v", copilot)
	}
}

func TestCopilotLoginNameAppearsNowhereInTheReport(t *testing.T) {
	t.Parallel()
	source := newQuotaSource()
	source.answer, _ = copilotquota.Parse([]byte(recordedPaidPlan))
	service := quotaServiceWithCopilot(t, t.TempDir(), source)

	encoded, err := json.Marshal(reportOf(t, service))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "octocat") {
		t.Fatalf("the report names the login: %s", encoded)
	}
}

func TestSecondAccountQuotasCallWithinFiveMinutesStartsNoCopilotProcess(t *testing.T) {
	t.Parallel()
	source := newQuotaSource()
	source.answer, _ = copilotquota.Parse([]byte(recordedPaidPlan))
	service := quotaServiceWithCopilot(t, t.TempDir(), source)

	reportOf(t, service)
	reportOf(t, service)

	if calls := source.calls.Load(); calls != 1 {
		t.Fatalf("the Copilot source was called %d times, want once", calls)
	}
}

func TestAccountQuotasAsksCopilotAgainAfterFiveMinutes(t *testing.T) {
	t.Parallel()
	source := newQuotaSource()
	source.answer, _ = copilotquota.Parse([]byte(recordedPaidPlan))
	service := quotaServiceWithCopilot(t, t.TempDir(), source)
	reportOf(t, service)

	service.now = func() time.Time { return quotaClock.Add(6 * time.Minute) }
	reportOf(t, service)

	if calls := source.calls.Load(); calls != 2 {
		t.Fatalf("the Copilot source was called %d times, want twice", calls)
	}
}

// A service that finds a read of another service younger than five minutes in
// the shared file starts no process of its own.
func TestAnotherServicesFreshCopilotReadSpareThisServiceTheProcess(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first := newQuotaSource()
	first.answer, _ = copilotquota.Parse([]byte(recordedPaidPlan))
	reportOf(t, quotaServiceWithCopilot(t, root, first))
	second := newQuotaSource()

	copilot := sourceOf(t, reportOf(t, quotaServiceWithCopilot(t, root, second)), "copilot")

	if second.calls.Load() != 0 || len(copilot.Limits) != 1 {
		t.Fatalf("second service: %d calls, copilot = %+v", second.calls.Load(), copilot)
	}
}

func TestCopilotWithoutADataSaysWhy(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"no credits":   {copilotquota.ErrNone, "reports no AI credits"},
		"not on PATH":  {&exec.Error{Name: "copilot", Err: exec.ErrNotFound}, "not found"},
		"other errors": {errors.New("account.getQuota: error -32000: octocat-the-user is not signed in"), "did not answer"},
	} {
		t.Run(name, func(t *testing.T) {
			source := newQuotaSource()
			source.err = test.err
			service := quotaServiceWithCopilot(t, t.TempDir(), source)

			copilot := sourceOf(t, reportOf(t, service), "copilot")

			if copilot.Status != "no-data" || !strings.Contains(copilot.Reason, test.want) || strings.Contains(copilot.Reason, "octocat") {
				t.Errorf("copilot = %+v, want no data with %q", copilot, test.want)
			}
		})
	}
}

func TestCopilotValuesOfAFailedRereadShowAsStaleWithTheirTime(t *testing.T) {
	t.Parallel()
	source := newQuotaSource()
	source.answer, _ = copilotquota.Parse([]byte(recordedPaidPlan))
	service := quotaServiceWithCopilot(t, t.TempDir(), source)
	reportOf(t, service)
	source.err = errors.New("boom")
	service.now = func() time.Time { return quotaClock.Add(time.Hour) }

	copilot := sourceOf(t, reportOf(t, service), "copilot")

	if copilot.Status != "stale" || len(copilot.Limits) != 1 || copilot.ReadAt.IsZero() || !strings.Contains(copilot.Reason, "did not answer") {
		t.Errorf("copilot = %+v", copilot)
	}
}

func TestCopilotWithoutASourceSaysItIsOff(t *testing.T) {
	t.Parallel()
	copilot := sourceOf(t, reportOf(t, quotaService(t, t.TempDir())), "copilot")

	if copilot.Status != "no-data" || !strings.Contains(copilot.Reason, "not read in this service") {
		t.Errorf("copilot = %+v", copilot)
	}
}

func TestUnlimitedCopilotPlanShowsUnlimited(t *testing.T) {
	t.Parallel()
	source := newQuotaSource()
	source.answer, _ = copilotquota.Parse([]byte(`{"quotaSnapshots":{"premium_interactions":{"isUnlimitedEntitlement":true,"entitlementRequests":-1,"hasQuota":true}}}`))
	service := quotaServiceWithCopilot(t, t.TempDir(), source)

	limit := limitOf(t, sourceOf(t, reportOf(t, service), "copilot"), "premium_interactions")

	if !limit.Unlimited || limit.Used != nil || limit.Entitled != nil {
		t.Errorf("limit = %+v", limit)
	}
}
