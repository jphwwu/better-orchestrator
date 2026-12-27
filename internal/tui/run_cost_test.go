package tui

import (
	"encoding/json"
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

func TestWorkerCostsShowPerRequestCountersAndFollowUpBudget(t *testing.T) {
	m := headerTestModel(t, 180)
	w := &m.data.Workers[0]
	w.Role = "writing"
	w.RunBudget = &core.RunBudget{RunID: "one", LimitNanoAIU: 120, ReserveNanoAIU: 30}
	w.RunCostGroup = "costs"
	w.RequestIDs = []string{"r1", "r2", "r3"}
	w.LatestRequestID = "r3"
	m.data.Requests = map[string]core.Request{
		"r1": {Cost: &core.CostRecord{Summary: "tokens (measured): 4 in"}},
		"r2": {Cost: &core.CostRecord{Summary: "tokens (partial): 2 in"}},
		"r3": {Status: "completed"},
	}
	detail := func() string { return strings.Join(m.workerDetailLines(180), "\n") }
	if got := detail(); !strings.Contains(got, "r1 · tokens (measured)") || !strings.Contains(got, "r2 · tokens (partial)") || !strings.Contains(got, "r3 · not reported") || !strings.Contains(got, "budget unknown") || strings.Contains(got, "0 reserved") {
		t.Fatalf("older service: %s", got)
	}
	remaining := int64(50)
	m.data.RunCostReports = map[string]core.RunCostReport{"costs": {Budget: &core.RunBudgetStatus{ReservedNanoAIU: 40, RemainingNanoAIU: &remaining}}}
	if err := json.Unmarshal([]byte(`{"next_paid_step":"review"}`), w); err != nil {
		t.Fatal(err)
	}
	if got := detail(); !strings.Contains(got, "review · price unknown") || !strings.Contains(got, "50 nano-AIU available") || !strings.Contains(got, "40 reserved") || !strings.Contains(got, "30 per start") {
		t.Fatalf("before review: %s", got)
	}
}
