package mcptools

import (
	"slices"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestAccountQuotasToolListsEverySourceOfAPrivateSession(t *testing.T) {
	report := callTool[core.AccountQuotaReport](t, "account_quotas", map[string]any{})

	var sources []string
	for _, source := range report.Sources {
		sources = append(sources, source.Source)
		if source.Status != core.QuotaNoData || source.Reason == "" {
			t.Errorf("%s = %+v: a service that read nothing says why", source.Source, source)
		}
	}
	if !slices.Equal(sources, core.QuotaSources) {
		t.Errorf("sources = %v, want %v", sources, core.QuotaSources)
	}
}
