package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

const credit = worker.NanoAIUPerCredit

func pointer[T any](v T) *T { return &v }

// fixture is a complete synthetic measurement: ten alternating pairs for every
// task type and cache state, the worker 5% above direct.
func fixture() input {
	in := input{Version: 1, Source: sourceSynthetic}
	for _, taskType := range taskTypes {
		for _, cache := range cacheStates {
			for i := range minPairs {
				run := func(name string, nano int64) side {
					return side{
						Model: "synthetic-model", Reasoning: "medium", Checkout: "0000000", Request: taskType + " question",
						Tools: []string{"read"}, Checks: []string{"sandbox", "review"},
						Attempts: []attempt{completed(fmt.Sprintf("%s-%s-%d-%s", taskType, cache, i, name), nano)},
						Quality:  quality{Rubric: "synthetic-rubric", Score: pointer(1.0)},
					}
				}
				in.Pairs = append(in.Pairs, pair{
					TaskType: taskType, Cache: cache, First: []string{"direct", "worker"}[i%2],
					Direct: run("direct", 100*credit), Worker: run("worker", 105*credit),
				})
			}
		}
	}
	return in
}

func completed(id string, nano int64) attempt {
	return attempt{ID: id, Outcome: "completed", Credits: &worker.Credits{NanoAIU: &nano, State: worker.CreditsExact}}
}

// providerFixture passes for measured counters, to reach the acceptance gate.
// The numbers stay made up.
func providerFixture() input {
	in := fixture()
	in.Source = sourceProvider
	in.ApprovedBudgetNanoAIU = pointer(100_000 * credit)
	return in
}

// checkGroup checks the first group (analysis, cold), the one the tests change.
func checkGroup(t *testing.T, r report, want verdict, reason string) {
	t.Helper()
	g := r.Groups[0]
	if g.Verdict != want || r.Comparison != want || r.Acceptance != want {
		t.Fatalf("group %s, comparison %s, acceptance %s, want %s: %v", g.Verdict, r.Comparison, r.Acceptance, want, g.Reasons)
	}
	if !strings.Contains(strings.Join(g.Reasons, "; "), reason) {
		t.Fatalf("reasons %v lack %q", g.Reasons, reason)
	}
}

func TestSyntheticNumbersNeverMeetAcceptance(t *testing.T) {
	r := compare(fixture())
	if r.Comparison != met || r.Acceptance != unproved || len(r.Groups) != 6 {
		t.Fatalf("comparison %s, acceptance %s, %d groups", r.Comparison, r.Acceptance, len(r.Groups))
	}
	if r := compare(providerFixture()); r.Acceptance != met {
		t.Fatalf("provider counters within budget: %s %v", r.Acceptance, r.Notes)
	}
}

func TestMedianLimitIsTenPercent(t *testing.T) {
	for _, tc := range []struct {
		extra int64
		want  verdict
	}{{0, met}, {1, notMet}} {
		in := providerFixture()
		for i := range minPairs {
			*in.Pairs[i].Worker.Attempts[0].Credits.NanoAIU = 110*credit + tc.extra
		}
		reason := ""
		if tc.want == notMet {
			reason = "cause and a concrete alternative"
		}
		checkGroup(t, compare(in), tc.want, reason)
	}
}

func TestMissingCountersAreUnproved(t *testing.T) {
	for name, change := range map[string]func(*side){
		"no attempts":            func(s *side) { s.Attempts = nil },
		"no credits":             func(s *side) { s.Attempts[0].Credits = nil },
		"no amount":              func(s *side) { s.Attempts[0].Credits.NanoAIU = nil },
		"partial":                func(s *side) { s.Attempts[0].Credits.State = worker.CreditsPartial },
		"unavailable":            func(s *side) { s.Attempts[0].Credits.State = worker.CreditsUnavailable },
		"no state":               func(s *side) { s.Attempts[0].Credits.State = "" },
		"negative":               func(s *side) { *s.Attempts[0].Credits.NanoAIU = -1 },
		"completed without cost": func(s *side) { *s.Attempts[0].Credits.NanoAIU = 0 },
		"retry without counter": func(s *side) {
			s.Attempts = append(s.Attempts, attempt{ID: "retry", Outcome: "aborted"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, direct := range []bool{true, false} {
				in := providerFixture()
				if direct {
					change(&in.Pairs[0].Direct)
				} else {
					change(&in.Pairs[0].Worker)
				}
				r := compare(in)
				checkGroup(t, r, unproved, "exact credit counters")
				if g := r.Groups[0]; g.WorkerMedianNanoAIU != nil || g.OverheadPercent != nil {
					t.Fatalf("medians over incomplete counters: %+v", g)
				}
			}
		})
	}
}

func TestAbortedRunsAndRetriesCount(t *testing.T) {
	in := providerFixture()
	for i := range minPairs {
		retry := completed(fmt.Sprintf("retry-%d", i), 6*credit)
		retry.Outcome = "aborted"
		in.Pairs[i].Worker.Attempts = append(in.Pairs[i].Worker.Attempts, retry)
	}
	r := compare(in)
	checkGroup(t, r, notMet, "110%")
	if got := *r.Groups[0].OverheadPercent; got != 11 {
		t.Fatalf("overhead %v%%, want 11%%", got)
	}
}

func TestRunsThatCannotBeComparedAreUnproved(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*input)
		reason string
	}{
		"model":     {func(in *input) { in.Pairs[0].Worker.Model = "other" }, "differ"},
		"reasoning": {func(in *input) { in.Pairs[0].Worker.Reasoning = "low" }, "differ"},
		"checkout":  {func(in *input) { in.Pairs[0].Worker.Checkout = "other" }, "differ"},
		"request":   {func(in *input) { in.Pairs[0].Worker.Request = "other" }, "differ"},
		"tools":     {func(in *input) { in.Pairs[0].Worker.Tools = []string{"read", "shell"} }, "differ"},
		"checks":    {func(in *input) { in.Pairs[0].Worker.Checks = []string{"sandbox"} }, "differ"},
		"rubric":    {func(in *input) { in.Pairs[0].Worker.Quality.Rubric = "other" }, "differ"},
		// The pair at index 10 is the first warm one.
		"warm runs differ":  {func(in *input) { in.Pairs[10].Worker.Model = "other" }, "differ"},
		"no checks":         {func(in *input) { in.Pairs[0].Worker.Checks = nil }, "are missing"},
		"no tool list":      {func(in *input) { in.Pairs[0].Direct.Tools = nil }, "are missing"},
		"nine pairs":        {func(in *input) { in.Pairs = in.Pairs[1:] }, "9 of 10"},
		"same side first":   {func(in *input) { in.Pairs[1].First = "direct" }, "alternate"},
		"no quality score":  {func(in *input) { in.Pairs[0].Worker.Quality.Score = nil }, "quality scores"},
		"score above range": {func(in *input) { in.Pairs[0].Worker.Quality.Score = pointer(2.0) }, "quality scores"},
	} {
		t.Run(name, func(t *testing.T) {
			in := providerFixture()
			tc.change(&in)
			checkGroup(t, compare(in), unproved, tc.reason)
		})
	}
}

func TestEveryCacheStateIsRequired(t *testing.T) {
	in := providerFixture()
	for i := range in.Pairs {
		in.Pairs[i].Cache = "cold"
	}
	r := compare(in)
	if warm := r.Groups[1]; warm.Cache != "warm" || warm.Pairs != 0 || warm.Verdict != unproved || r.Acceptance != unproved {
		t.Fatalf("warm group %+v, acceptance %s", warm, r.Acceptance)
	}
}

func TestLowerQualityIsNotMet(t *testing.T) {
	// One failed run leaves the median at 1.
	in := providerFixture()
	in.Pairs[0].Worker.Quality.Score = pointer(0.0)
	checkGroup(t, compare(in), notMet, "quality is below")
}

func TestRealCallsNeedAnApprovedBudget(t *testing.T) {
	for name, budget := range map[string]*int64{"none": nil, "exceeded": pointer(credit)} {
		t.Run(name, func(t *testing.T) {
			in := providerFixture()
			in.ApprovedBudgetNanoAIU = budget
			if r := compare(in); r.Comparison != met || r.Acceptance != unproved || len(r.Notes) != 1 {
				t.Fatalf("comparison %s, acceptance %s, notes %v", r.Comparison, r.Acceptance, r.Notes)
			}
		})
	}
}

func TestUnreportedInputComponentsStayUnknown(t *testing.T) {
	in := providerFixture()
	for i := range minPairs {
		in.Pairs[i].Worker.InputTokens = map[string]int64{"charter": 900}
	}
	in.Pairs[0].Direct.InputTokens = map[string]int64{"charter": 100}
	tokens := compare(in).Groups[0].InputTokens
	if m := tokens["charter"]; m.Direct != nil || m.Worker == nil || *m.Worker != 900 {
		t.Fatalf("charter %+v", m)
	}
	if m := tokens["history"]; m.Direct != nil || m.Worker != nil || len(tokens) != len(components) {
		t.Fatalf("history %+v of %d components", m, len(tokens))
	}
}

func TestRunExitStatus(t *testing.T) {
	write := func(content []byte) string {
		path := filepath.Join(t.TempDir(), "measurement.json")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	encode := func(in input) string {
		content, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		return write(content)
	}
	over := providerFixture()
	for i := range minPairs {
		*over.Pairs[i].Worker.Attempts[0].Credits.NanoAIU = 200 * credit
	}
	repeated := providerFixture()
	repeated.Pairs[1].Worker.Attempts[0].ID = repeated.Pairs[0].Worker.Attempts[0].ID

	for name, tc := range map[string]struct {
		path string
		want int
	}{
		"met":              {encode(providerFixture()), 0},
		"not met":          {encode(over), 1},
		"synthetic":        {encode(fixture()), 2},
		"example":          {"testdata/synthetic-incomplete.json", 2},
		"replayed attempt": {encode(repeated), 3},
		"unknown field":    {write([]byte(`{"version":1,"source":"synthetic","credit":1}`)), 3},
		"trailing data":    {write([]byte(`{"version":1,"source":"synthetic"} {}`)), 3},
		"unknown source":   {write([]byte(`{"version":1,"source":"guess"}`)), 3},
		"no such file":     {filepath.Join(t.TempDir(), "missing.json"), 3},
	} {
		t.Run(name, func(t *testing.T) {
			var first, second, stderr bytes.Buffer
			got := run([]string{tc.path}, &first, &stderr)
			if got != tc.want {
				t.Fatalf("exit %d, want %d: %s", got, tc.want, stderr.String())
			}
			run([]string{tc.path}, &second, &stderr)
			if first.String() != second.String() {
				t.Fatal("the same file gave two different reports")
			}
		})
	}
}
