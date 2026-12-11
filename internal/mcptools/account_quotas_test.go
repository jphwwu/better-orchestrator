package mcptools

import (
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
	if len(sources) != 4 || sources[0] != "codex" || sources[1] != "claude-code" || sources[2] != "copilot" || sources[3] != "opencode-reporter" {
		t.Errorf("sources = %v", sources)
	}
}
