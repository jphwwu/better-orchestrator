package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// The acceptance bar of the comparison.
const (
	minPairs = 10 // for each task type and cache state
	// The worker's median credits may be at most 110% of the direct median.
	limitNumerator, limitDenominator = 11, 10
	// maxNanoAIU bounds what one side of a pair can have spent (a million
	// credits), so that the integer comparison cannot overflow.
	maxNanoAIU = 1_000_000 * worker.NanoAIUPerCredit
	// maxTotalNanoAIU caps the running total for the budget check.
	maxTotalNanoAIU = 1000 * maxNanoAIU
)

var (
	taskTypes   = []string{"analysis", "bugfix", "review"}
	cacheStates = []string{"cold", "warm"}
	// components are the parts of the additional input that are broken down.
	components = []string{"charter", "tools", "history", "diff", "repeated_output"}
)

const (
	sourceSynthetic = "synthetic" // made-up numbers: never acceptance
	sourceProvider  = "provider"  // counters of approved real calls
)

type verdict string

const (
	met      verdict = "met"
	notMet   verdict = "not_met"
	unproved verdict = "unproved"
)

// input is one measurement file.
type input struct {
	Version int    `json:"version"`
	Source  string `json:"source"`
	// ApprovedBudgetNanoAIU is the total budget approved for the real calls,
	// direct and worker together.
	ApprovedBudgetNanoAIU *int64 `json:"approved_budget_nano_aiu,omitempty"`
	// Pairs are listed in the order they ran.
	Pairs []pair `json:"pairs"`
}

// pair is the same request run once directly and once through a worker.
type pair struct {
	TaskType string `json:"task_type"`
	Cache    string `json:"cache"`
	First    string `json:"first"` // the side that ran first: direct or worker
	Direct   side   `json:"direct"`
	Worker   side   `json:"worker"`
}

type side struct {
	Model     string   `json:"model"`
	Reasoning string   `json:"reasoning"`
	Checkout  string   `json:"checkout"` // commit ID
	Request   string   `json:"request"`  // the request's text or its digest
	Tools     []string `json:"tools"`    // allowed tools
	// Checks are the safety rules, file access tests, tests and reviews that
	// applied to this run.
	Checks []string `json:"checks"`
	// InputTokens attributes input tokens to components. A component that
	// cannot be measured is left out and stays unknown.
	InputTokens map[string]int64 `json:"input_tokens,omitempty"`
	measurements
}

// measurements are reported for each side, without copying the request text.
type measurements struct {
	Parallelism  int      `json:"parallelism"`
	OfferedTools []string `json:"offered_tools"`
	// Only the first call measures the cache before this run has warmed it.
	FirstCallCachedInput *int64      `json:"first_call_cached_input"`
	Tokens               tokenCounts `json:"tokens"`
	Quality              quality     `json:"quality"`
	// Attempts holds every model call series that spent credits for this run,
	// aborted runs and retries included.
	Attempts []attempt `json:"attempts"`
}

type tokenCounts struct {
	Input       *int64 `json:"input"`
	CachedInput *int64 `json:"cached_input"`
	Output      *int64 `json:"output"`
}

func (s side) validTokens() bool {
	t := s.Tokens
	return t.Input != nil && *t.Input > 0 && t.CachedInput != nil && *t.CachedInput >= 0 && *t.CachedInput <= *t.Input &&
		t.Output != nil && *t.Output >= 0 && (s.FirstCallCachedInput == nil || *s.FirstCallCachedInput <= *t.CachedInput)
}

type attempt struct {
	ID      string          `json:"id"`
	Cause   string          `json:"cause,omitempty"`
	Outcome string          `json:"outcome"` // completed, aborted or failed
	Credits *worker.Credits `json:"credits,omitempty"`
}

type quality struct {
	Rubric string   `json:"rubric"`
	Score  *float64 `json:"score"` // 0 to 1
}

type report struct {
	Source string `json:"source"`
	// Comparison is the result of the arithmetic over the file's numbers.
	Comparison verdict `json:"comparison"`
	// Acceptance is the gate: only provider counters within an approved budget
	// can meet it.
	Acceptance verdict  `json:"acceptance"`
	Notes      []string `json:"notes"`
	Groups     []group  `json:"groups"`
}

type sideDetail struct {
	measurements
	Retries *int `json:"retries"`
}

func (s side) detail() sideDetail {
	d := sideDetail{measurements: s.measurements}
	if n := len(s.Attempts) - 1; n >= 0 {
		d.Retries = &n
	}
	return d
}

type pairDetail struct {
	First   string     `json:"first"`
	Direct  sideDetail `json:"direct"`
	Worker  sideDetail `json:"worker"`
	Reasons []string   `json:"reasons"`
}

type group struct {
	TaskType string  `json:"task_type"`
	Cache    string  `json:"cache"`
	Pairs    int     `json:"pairs"`
	Verdict  verdict `json:"verdict"`
	// The medians are null unless every attempt of every pair has an exact
	// counter.
	DirectMedianNanoAIU *float64               `json:"direct_median_nano_aiu"`
	WorkerMedianNanoAIU *float64               `json:"worker_median_nano_aiu"`
	OverheadPercent     *float64               `json:"overhead_percent"`
	InputTokens         map[string]tokenMedian `json:"input_tokens"`
	Reasons             []string               `json:"reasons"`
	Details             []pairDetail           `json:"details"`
}

// tokenMedian is null for a side that did not report the component in every
// pair.
type tokenMedian struct {
	Direct *float64 `json:"direct"`
	Worker *float64 `json:"worker"`
}

// parse reads a measurement file and refuses what it cannot interpret. Missing
// measurements are not refused here: compare reports them as unproved.
func parse(r io.Reader) (input, error) {
	var in input
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return input{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return input{}, errors.New("data after the measurement object")
	}
	if in.Version != 1 {
		return input{}, fmt.Errorf("unsupported version %d", in.Version)
	}
	if in.Source != sourceSynthetic && in.Source != sourceProvider {
		return input{}, fmt.Errorf("unknown source %q", in.Source)
	}

	seen := map[string]bool{}
	for i, p := range in.Pairs {
		if !slices.Contains(taskTypes, p.TaskType) || !slices.Contains(cacheStates, p.Cache) {
			return input{}, fmt.Errorf("pair %d: unknown task type %q or cache state %q", i+1, p.TaskType, p.Cache)
		}
		if p.First != "direct" && p.First != "worker" {
			return input{}, fmt.Errorf("pair %d: first must be direct or worker", i+1)
		}
		for _, s := range []side{p.Direct, p.Worker} {
			for name, count := range s.InputTokens {
				if !slices.Contains(components, name) || count < 0 {
					return input{}, fmt.Errorf("pair %d: invalid input component %q", i+1, name)
				}
			}
			for _, a := range s.Attempts {
				if a.Outcome != "completed" && a.Outcome != "aborted" && a.Outcome != "failed" {
					return input{}, fmt.Errorf("pair %d: unknown outcome %q", i+1, a.Outcome)
				}
				// A replayed record must not count twice.
				if a.ID == "" || seen[a.ID] {
					return input{}, fmt.Errorf("pair %d: attempt ID %q is empty or repeated", i+1, a.ID)
				}
				seen[a.ID] = true
			}
		}
	}
	return in, nil
}

// spent sums the credits of all attempts. complete is false when any counter is
// missing or is only a lower bound; total then holds what is known.
func (s side) spent() (total int64, complete bool) {
	complete = len(s.Attempts) > 0
	for _, a := range s.Attempts {
		c := a.Credits
		if c == nil || c.NanoAIU == nil || *c.NanoAIU < 0 || *c.NanoAIU > maxNanoAIU {
			complete = false
			continue
		}
		// A completed model run that cost nothing is a counter that did not move.
		if c.State != worker.CreditsExact || (*c.NanoAIU == 0 && a.Outcome == "completed") {
			complete = false
		}
		total = min(total+*c.NanoAIU, maxNanoAIU+1)
	}
	return total, complete && total <= maxNanoAIU
}

// setup is what must be identical for two runs to be comparable.
func (s side) setup() (string, bool) {
	tools, checks := slices.Sorted(slices.Values(s.Tools)), slices.Sorted(slices.Values(s.Checks))
	offered := slices.Sorted(slices.Values(s.OfferedTools))
	// An empty tool list is a valid setup; a missing one is not.
	known := s.Model != "" && s.Reasoning != "" && s.Checkout != "" && s.Request != "" &&
		s.Tools != nil && s.OfferedTools != nil && len(checks) > 0 && s.Quality.Rubric != ""
	return fmt.Sprintf("%q %q %q %q %q %q %q %q", s.Model, s.Reasoning, s.Checkout, s.Request, tools, offered, checks, s.Quality.Rubric), known
}

// twiceMedian is the sum of the two middle values, which keeps the comparison
// of two medians in integers.
func twiceMedian(values []int64) int64 {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[(len(sorted)-1)/2] + sorted[len(sorted)/2]
}

func median(values []int64) *float64 {
	m := float64(twiceMedian(values)) / 2
	return &m
}

func (p pair) setupProblems(previousFirst string) []string {
	reasons := []string{}
	if p.Direct.Parallelism <= 0 || p.Direct.Parallelism != p.Worker.Parallelism {
		reasons = append(reasons, "parallelism must be positive and identical within each pair")
	}
	if p.First == previousFirst {
		reasons = append(reasons, "the side that runs first does not alternate")
	}
	dSetup, dKnown := p.Direct.setup()
	wSetup, wKnown := p.Worker.setup()
	if !dKnown || !wKnown {
		reasons = append(reasons, "model, reasoning, checkout, request, tools, offered_tools, checks or rubric are missing")
	}
	if dSetup != wSetup {
		reasons = append(reasons, "model, reasoning, checkout, request, tools, offered_tools, checks or rubric differ")
	}
	for _, s := range []side{p.Direct, p.Worker} {
		count := s.FirstCallCachedInput
		if count == nil || *count < 0 || (*count > 0) != (p.Cache == "warm") {
			reasons = append(reasons, "cache state needs matching first-call cached input on both sides")
			break
		}
	}

	if !p.Direct.validTokens() || !p.Worker.validTokens() {
		reasons = append(reasons, "token counters are missing or inconsistent")
	}
	return reasons
}

func compareGroup(taskType, cache string, pairs []pair, setupsDiffer bool) group {
	g := group{
		TaskType: taskType, Cache: cache, Pairs: len(pairs),
		InputTokens: map[string]tokenMedian{}, Reasons: []string{}, Details: make([]pairDetail, 0, len(pairs)),
	}
	var gaps, failures []string
	interrupted := false

	if len(pairs) < minPairs {
		gaps = append(gaps, fmt.Sprintf("%d of %d required pairs", len(pairs), minPairs))
	}

	var direct, orchestrated []int64
	var directScores, workerScores []float64
	previousFirst := ""
	for _, p := range pairs {
		detail := pairDetail{First: p.First, Direct: p.Direct.detail(), Worker: p.Worker.detail()}
		detail.Reasons = p.setupProblems(previousFirst)
		previousFirst = p.First
		d, dExact := p.Direct.spent()
		w, wExact := p.Worker.spent()
		if dExact && wExact {
			direct, orchestrated = append(direct, d), append(orchestrated, w)
		} else {
			detail.Reasons = append(detail.Reasons, "missing exact credit counters for every attempt")
		}

		ds, ws := p.Direct.Quality.Score, p.Worker.Quality.Score
		if ds == nil || *ds < 0 || *ds > 1 || ws == nil || *ws < 0 || *ws > 1 {
			detail.Reasons = append(detail.Reasons, "quality scores are missing or outside 0 to 1")
		} else {
			directScores, workerScores = append(directScores, *ds), append(workerScores, *ws)
		}
		for _, reason := range detail.Reasons {
			if !slices.Contains(gaps, reason) {
				gaps = append(gaps, reason)
			}
		}
		for _, s := range []side{p.Direct, p.Worker} {
			for _, a := range s.Attempts {
				if a.Outcome != "completed" {
					interrupted = true
					detail.Reasons = append(detail.Reasons, fmt.Sprintf("attempt %s %s", a.ID, a.Outcome))
				}
			}
		}
		g.Details = append(g.Details, detail)
	}
	if setupsDiffer {
		gaps = append(gaps, "setups differ across runs of this task type")
	}

	for _, name := range components {
		var values [2][]int64
		for _, p := range pairs {
			for i, s := range []side{p.Direct, p.Worker} {
				if count, ok := s.InputTokens[name]; ok {
					values[i] = append(values[i], count)
				}
			}
		}
		var m tokenMedian
		if len(pairs) > 0 && len(values[0]) == len(pairs) {
			m.Direct = median(values[0])
		}
		if len(pairs) > 0 && len(values[1]) == len(pairs) {
			m.Worker = median(values[1])
		}
		g.InputTokens[name] = m
	}

	// Dropping pairs would bias the medians. Charge retries in full: an
	// interrupted run can prove an overrun but cannot establish a saving.
	if len(gaps) == 0 {
		g.DirectMedianNanoAIU, g.WorkerMedianNanoAIU = median(direct), median(orchestrated)
		base, cost := twiceMedian(direct), twiceMedian(orchestrated)
		overLimit := limitDenominator*cost > limitNumerator*base
		worse := worseQuality(directScores, workerScores)
		if base == 0 {
			gaps = append(gaps, "the direct median is zero")
		} else {
			if overLimit {
				failures = append(failures, "median credits exceed 110% of direct: state the cause and a concrete alternative")
			}
			if worse {
				failures = append(failures, "the worker's solution quality is below direct")
			}
			if overLimit || (!interrupted && !worse) {
				percent := 100 * float64(cost-base) / float64(base)
				g.OverheadPercent = &percent
			}
		}
	}
	if interrupted {
		gaps = append(gaps, "aborted or failed attempts prevent acceptance")
	}
	switch {
	case len(failures) > 0:
		g.Verdict = notMet
	case len(gaps) > 0:
		g.Verdict = unproved
	default:
		g.Verdict = met
	}
	g.Reasons = append(append(g.Reasons, failures...), gaps...)
	return g
}

// worseQuality says whether the worker's median or total score is below the
// direct one. The total catches failed runs that a median hides.
func worseQuality(direct, orchestrated []float64) bool {
	summary := func(scores []float64) (middle, total float64) {
		sorted := slices.Sorted(slices.Values(scores))
		// Adding in sorted order makes equal sets of scores give equal totals.
		for _, score := range sorted {
			total += score
		}
		return (sorted[(len(sorted)-1)/2] + sorted[len(sorted)/2]) / 2, total
	}
	directMedian, directTotal := summary(direct)
	workerMedian, workerTotal := summary(orchestrated)
	return workerMedian < directMedian || workerTotal < directTotal
}

func compare(in input) report {
	r := report{Source: in.Source, Notes: []string{}, Groups: []group{}}
	for _, taskType := range taskTypes {
		// The setup is the same for every run of a task type, cold and warm.
		setups := map[string]bool{}
		for _, p := range in.Pairs {
			if p.TaskType == taskType {
				for _, s := range []side{p.Direct, p.Worker} {
					setup, _ := s.setup()
					setups[setup] = true
				}
			}
		}
		for _, cache := range cacheStates {
			var pairs []pair
			for _, p := range in.Pairs {
				if p.TaskType == taskType && p.Cache == cache {
					pairs = append(pairs, p)
				}
			}
			r.Groups = append(r.Groups, compareGroup(taskType, cache, pairs, len(setups) > 1))
		}
	}

	r.Comparison = met
	for _, g := range r.Groups {
		if g.Verdict == notMet || (g.Verdict == unproved && r.Comparison == met) {
			r.Comparison = g.Verdict
		}
	}

	r.Acceptance = r.Comparison
	if in.Source == sourceSynthetic {
		r.Acceptance = unproved
		r.Notes = append(r.Notes, "synthetic numbers test this tool only; the acceptance gate needs provider counters")
		return r
	}

	var total int64
	for _, p := range in.Pairs {
		for _, s := range []side{p.Direct, p.Worker} {
			spent, _ := s.spent()
			total = min(total+spent, maxTotalNanoAIU)
		}
	}
	switch {
	case in.ApprovedBudgetNanoAIU == nil || *in.ApprovedBudgetNanoAIU <= 0:
		r.Notes = append(r.Notes, "no approved budget for the real calls")
	case total > *in.ApprovedBudgetNanoAIU:
		r.Notes = append(r.Notes, "recorded credits exceed the approved budget")
	default:
		return r
	}
	if r.Acceptance == met {
		r.Acceptance = unproved
	}
	return r
}
