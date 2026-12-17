package local

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestAccountQuotasRouteAnswersWhatTheServiceReadsFromTheSharedFile(t *testing.T) {
	client, service := capabilityRoutes(t)
	service.SetPlanLimitsFile(filepath.Join(t.TempDir(), core.PlanLimitsFileName))

	report, err := client.AccountQuotas(t.Context())

	if err != nil || len(report.Sources) != len(core.QuotaSources) || report.Sources[0].Source != core.QuotaSourceCodex || report.Sources[0].Status != core.QuotaNoData {
		t.Fatalf("report = %+v, %v", report, err)
	}
}

// The TUI's Quotas view asks on the user's socket.
func TestAccountQuotasRouteIsOnTheUsersSocketForTheQuotasView(t *testing.T) {
	_, service := capabilityRoutes(t)

	response := httptest.NewRecorder()
	serverFor(service, user).Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/account-quotas", nil))

	if response.Code != http.StatusOK {
		t.Errorf("the user's socket answered %d", response.Code)
	}
}

// An older service answers a bare 404; the client says to update it.
func TestAccountQuotasOnAnOlderServiceSaysToUpdateTheService(t *testing.T) {
	client := clientForDirectory(t.TempDir(), coordinator)
	client.http.Transport = handlerTransport{http.NotFoundHandler()}

	_, err := client.AccountQuotas(t.Context())

	if err == nil || !strings.Contains(err.Error(), "update the service") {
		t.Errorf("error = %v", err)
	}
}

func TestPlanLimitsRefreshIntervalComesFromTheEnvironment(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"":      core.DefaultPlanLimitsRefresh,
		"250ms": 250 * time.Millisecond,
		"0":     0,
		"-5s":   core.DefaultPlanLimitsRefresh,
		"soon":  core.DefaultPlanLimitsRefresh,
	} {
		t.Setenv(planLimitsRefreshEnv, value)
		if got := planLimitsRefresh(); got != want {
			t.Errorf("%s=%q gave %s, want %s", planLimitsRefreshEnv, value, got, want)
		}
	}
}

// The variable that keeps tests away from the Keychain leaves OpenCode Go and
// OpenRouter unread, and says so.
func TestProviderQuotasOffLeavesTheKeychainUnread(t *testing.T) {
	_, service := capabilityRoutes(t)
	configureQuotaReads(service, "")

	report, err := service.AccountQuotas(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range report.Sources {
		if (source.Source == core.QuotaSourceOpenCodeGo || source.Source == core.QuotaSourceOpenRouter) &&
			!strings.Contains(source.Reason, "not read in this service") {
			t.Errorf("%s = %+v", source.Source, source)
		}
	}
}
