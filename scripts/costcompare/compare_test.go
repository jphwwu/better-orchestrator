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
					cached := int64(0)
					if cache == "warm" {
						cached = 20
					}
					return side{
						Model: "synthetic-model", Reasoning: "medium", Checkout: "0000000", Request: taskType + " question",
						Tools: []string{"read"}, Checks: []string{"sandbox", "review"},
						measurements: measurements{
							FirstCallCachedInput: &cached, Parallelism: 1, OfferedTools: []string{"read"},
							Tokens:   tokenCounts{Input: pointer(int64(100)), CachedInput: &cached, Output: pointer(int64(12))},
							Attempts: []attempt{completed(fmt.Sprintf("%s-%s-%d-%s", taskType, cache, i, name), nano)},
							Quality:  quality{Rubric: "synthetic-rubric", Score: pointer(1.0)},
						},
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

func TestCacheNeedsEvidenceOnBothSides(t *testing.T) {
	for name, count := range map[string]*int64{"missing": nil, "negative": pointer(int64(-1)), "warm": pointer(int64(1))} {
		t.Run(name, func(t *testing.T) {
			in := providerFixture()
			in.Pairs[0].Worker.FirstCallCachedInput = count
			checkGroup(t, compare(in), unproved, "cache")
		})
	}
	in := providerFixture()
	in.Pairs[minPairs].Direct.FirstCallCachedInput = pointer(int64(0))
	if r := compare(in); r.Groups[1].Verdict != unproved || r.Acceptance != unproved {
		t.Fatal("warm pair accepted with a cold direct call")
	}
}

func TestActualToolScopeAndParallelismMustMatch(t *testing.T) {
	for name, tc := range map[string]struct {
		set    func(*side)
		reason string
	}{
		"missing parallelism": {func(s *side) { s.Parallelism = 0 }, "parallelism"},
		"four versus one":     {func(s *side) { s.Parallelism = 4 }, "parallelism"},
		"missing tools":       {func(s *side) { s.OfferedTools = nil }, "offered_tools"},
		"more tools":          {func(s *side) { s.OfferedTools = []string{"read", "shell"} }, "offered_tools"},
	} {
		t.Run(name, func(t *testing.T) {
			in := providerFixture()
			tc.set(&in.Pairs[0].Worker)
			r := compare(in)
			checkGroup(t, r, unproved, tc.reason)
			if r.Groups[0].OverheadPercent != nil {
				t.Error("incomparable costs presented as overhead")
			}
		})
	}
}

func TestAbortsCannotEstablishSavings(t *testing.T) {
	for _, outcome := range []string{"aborted", "failed"} {
		in := providerFixture()
		in.Pairs[0].Worker.Attempts[0].Outcome = outcome
		r := compare(in)
		checkGroup(t, r, unproved, outcome)
		if r.Groups[0].OverheadPercent != nil {
			t.Fatal("aborted worker received an overhead percentage")
		}
	}
}

func TestReportRetainsIncomparableAndInterruptedCosts(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := run([]string{"testdata/synthetic-incomplete.json"}, &out, &stderr); code != 2 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var r struct {
		Groups []struct {
			Details []struct {
				Reasons []string
				Worker  struct {
					Retries      int
					Parallelism  int
					OfferedTools []string `json:"offered_tools"`
					Tokens       struct {
						Input       int
						CachedInput int `json:"cached_input"`
						Output      int
					}
					Quality  quality
					Attempts []struct {
						Outcome string
						Cause   string
						Credits worker.Credits
					}
				}
			}
		}
	}
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Groups) == 0 || len(r.Groups[0].Details) != 1 {
		t.Fatal("missing pair details")
	}
	detail := r.Groups[0].Details[0]
	w := detail.Worker
	if !strings.Contains(strings.Join(detail.Reasons, " "), "parallelism") || w.Retries != 1 || w.Parallelism != 4 ||
		len(w.OfferedTools) != 1 || w.OfferedTools[0] != "read" || w.Tokens.Input != 1400 || w.Tokens.CachedInput != 50 || w.Tokens.Output != 57 ||
		w.Quality.Rubric != "synthetic-rubric" || w.Quality.Score == nil || *w.Quality.Score != 1 {
		t.Fatalf("evidence: %+v", detail)
	}
	if len(w.Attempts) != 2 || w.Attempts[0].Outcome != "aborted" || w.Attempts[0].Cause != "timeout" ||
		w.Attempts[0].Credits.State != worker.CreditsPartial || w.Attempts[0].Credits.NanoAIU == nil || *w.Attempts[0].Credits.NanoAIU != 250000000 ||
		w.Attempts[1].Credits.NanoAIU == nil || *w.Attempts[1].Credits.NanoAIU != 1050000000 {
		t.Fatalf("costs: %+v", w.Attempts)
	}
}

func TestTokenEvidenceMustReconcile(t *testing.T) {
	for name, change := range map[string]func(*side){
		"missing input":         func(s *side) { s.Tokens.Input = nil },
		"missing cached":        func(s *side) { s.Tokens.CachedInput = nil },
		"missing output":        func(s *side) { s.Tokens.Output = nil },
		"empty input":           func(s *side) { s.Tokens.Input = pointer(int64(0)) },
		"negative output":       func(s *side) { s.Tokens.Output = pointer(int64(-1)) },
		"overcount":             func(s *side) { s.Tokens.CachedInput = pointer(int64(101)) },
		"impossible first call": func(s *side) { s.FirstCallCachedInput = pointer(int64(21)) },
	} {
		t.Run(name, func(t *testing.T) {
			in := providerFixture()
			change(&in.Pairs[minPairs].Direct)
			r := compare(in)
			if g := r.Groups[1]; r.Acceptance != unproved || g.Verdict != unproved || !strings.Contains(strings.Join(g.Reasons, " "), "token") {
				t.Fatalf("acceptance %s, reasons %v", r.Acceptance, g.Reasons)
			}
		})
	}
}

func TestCheaperButWorseResultsShowNoSaving(t *testing.T) {
	in := providerFixture()
	for i := range minPairs {
		in.Pairs[i].Worker.Attempts[0].Credits.NanoAIU = pointer(50 * credit)
	}
	in.Pairs[0].Worker.Quality.Score = pointer(0.0)
	r := compare(in)
	checkGroup(t, r, notMet, "quality is below")
	if r.Groups[0].OverheadPercent != nil {
		t.Fatalf("reported %v%% for worse quality", *r.Groups[0].OverheadPercent)
	}
}
