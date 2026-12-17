package local

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/codexquota"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/keychain"
	"github.com/jphwwu/better-orchestrator/internal/providerquota"
)

// planLimitsRefreshEnv sets how often a service asks an open Codex session for
// the account's plan limits again, as a duration such as 5m. Zero turns the
// re-read off.
const planLimitsRefreshEnv = "BETTER_ORCHESTRATOR_PLAN_LIMITS_REFRESH"

func planLimitsRefresh() time.Duration {
	value := os.Getenv(planLimitsRefreshEnv)
	if value == "" {
		return core.DefaultPlanLimitsRefresh
	}

	interval, err := time.ParseDuration(value)
	if err != nil || interval < 0 {
		log.Printf("Ignoring %s=%q: use a duration such as 5m, or 0 to turn the re-read off", planLimitsRefreshEnv, value)
		return core.DefaultPlanLimitsRefresh
	}

	return interval
}

// providerQuotasOffEnv, set to any value, keeps a service from reading the
// Keychain and asking OpenCode Go and OpenRouter: the keys and accounts are
// the user's, and a test fixture never reaches them.
const providerQuotasOffEnv = "BETTER_ORCHESTRATOR_NO_PROVIDER_QUOTAS"

// configureQuotaReads turns on the reads of account_quotas beyond the
// runtimes' own reports: a short Codex App Server when no Codex session read
// the limits lately, and OpenCode Go and OpenRouter with the keys from the
// Keychain.
func configureQuotaReads(service *core.Service, codexBinary string) {
	if codexBinary != "" {
		service.SetCodexAccountReader(codexquota.Reader{Binary: codexBinary}.Read)
	}
	if os.Getenv(providerQuotasOffEnv) != "" {
		return
	}
	binary, err := resolvedExecutable()
	if err != nil {
		binary = ""
	}
	service.SetQuotaKeyStore(keychain.New(binary), providerquota.Client{})
}

// registerAccountQuotas serves account_quotas to the coordinating agent and
// to the TUI's Quotas view on the user's socket. A read it starts is limited
// to one every five minutes per source over the services of the state root.
func registerAccountQuotas(mux *http.ServeMux, service *core.Service, actor role) {
	mux.HandleFunc("GET /account-quotas", func(w http.ResponseWriter, r *http.Request) {
		report, err := service.AccountQuotas(r.Context())
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})
}

// AccountQuotas asks the service for the plan limits of every account. An
// older service without the route answers that it needs an update.
func (c *Client) AccountQuotas(ctx context.Context) (core.AccountQuotaReport, error) {
	report, err := call[core.AccountQuotaReport](ctx, c, http.MethodGet, "/account-quotas", nil)
	return report, err
}
