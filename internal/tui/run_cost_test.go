package tui

import (
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func TestRunCostSectionsShowOwnerAndVisibleVersusFullRun(t *testing.T) {
	m := testModel(180, 30)
	m.settings = &local.TUISettings{WorkerGrouping: local.GroupByRun}
	m.data.Workers = []core.Worker{
		{ID: "one", WorkerIdentity: core.WorkerIdentity{RunLabel: "Release"}, RunCostGroup: "a", RequestIDs: []string{"r1"}},
		{ID: "two", WorkerIdentity: core.WorkerIdentity{RunLabel: "Release"}, RunCostGroup: "b", RequestIDs: []string{"r2"}},
	}
	m.data.Requests = map[string]core.Request{
		"r1": {Receipt: core.Receipt{RequestID: "r1", WorkerID: "one"}, Cost: &core.CostRecord{
			State: core.CostMeasured, Runtime: core.RuntimeCodex, Tokens: &core.TokenCounts{InputTokens: 2},
		}},
		"r2": {Receipt: core.Receipt{RequestID: "r2", WorkerID: "two"}},
	}
	m.data.RunCostReports = map[string]core.RunCostReport{
		"a": {Label: "Release", OwnerLabel: "Alice", Full: core.CostSum{Parts: 2, Summary: "codex 5 in, 0 out tokens"}},
		"b": {Label: "Release", OwnerLabel: "Bob", Full: core.CostSum{Parts: 1, Summary: "not reported"}},
	}
	sections := m.workerSections()
	if len(sections) != 2 {
		t.Fatalf("same-label runs are grouped: %+v", sections)
	}
	for _, section := range sections {
		switch section.key.value {
		case "a":
			if section.label != "Release · Alice" || !strings.Contains(section.detail, "visible codex 2 in") ||
				!strings.Contains(section.detail, "full run codex 5 in") {
				t.Fatalf("filtered section = %q, %q", section.label, section.detail)
			}
		case "b":
			if section.label != "Release · Bob" || section.detail != "full run not reported" {
				t.Fatalf("separate owner's section = %q, %q", section.label, section.detail)
			}
		default:
			t.Fatalf("unexpected section = %+v", section)
		}
	}
}
