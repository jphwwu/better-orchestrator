package local

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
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

// registerAccountQuotas serves account_quotas to the coordinating agent. It
// only reads, and it starts no Codex or Claude process.
func registerAccountQuotas(mux *http.ServeMux, service *core.Service, actor role) {
	if actor != coordinator {
		return
	}

	mux.HandleFunc("GET /account-quotas", func(w http.ResponseWriter, r *http.Request) {
		report, err := service.AccountQuotas(r.Context())
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})
}

// AccountQuotas asks the shared service for the plan limits of every account.
func (c *Client) AccountQuotas(ctx context.Context) (core.AccountQuotaReport, error) {
	report, err := call[core.AccountQuotaReport](ctx, c, http.MethodGet, "/account-quotas", nil)
	return report, olderServiceAnswer(err)
}
