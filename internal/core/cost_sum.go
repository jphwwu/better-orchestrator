package core

import (
	"slices"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Kinds of CostUnit. Counts of different runtimes, and tokens next to dollars,
// are never added to each other: each is its own unit.
const (
	costTokens         = "tokens"
	costCredits        = "credits"
	costAPIPriceUSD    = "api_price_equivalent_usd"
	costRuntimeFigure  = "runtime_cost_usd"
	costKindReview     = "review"
	costKindVerifier   = "verification"
	costKindCorrection = "correction"
)

// CostUnit is the sum of one kind of figure of one runtime.
type CostUnit struct {
	Kind    string  `json:"kind"`
	Runtime Runtime `json:"runtime"`
	// Tokens is set for kind tokens, USD for the two dollar kinds.
	Tokens  *TokenCounts    `json:"tokens,omitempty"`
	USD     *float64        `json:"usd,omitempty"`
	Credits *worker.Credits `json:"credits,omitempty"`
	// Parts is how many records contributed to this unit.
	Parts int `json:"parts"`
	// Partial amounts are included in the unit's totals. Keeping them
	// separately lets readers reconcile the measured and partial portions.
	PartialTokens  *TokenCounts `json:"partial_tokens,omitempty"`
	PartialNanoAIU *int64       `json:"partial_nano_aiu,omitempty"`
	PartialUSD     *float64     `json:"partial_usd,omitempty"`
}

// CostInclude names a request that a sum counts besides the request it
// belongs to, and why it belongs to it: review, verification or correction.
type CostInclude struct {
	RequestID string `json:"request_id"`
	Kind      string `json:"kind"`
}

// CostSum adds the cost records of several requests: a request with its
// reviews, verifiers and correction rounds, or the root requests of a run. It
// lists each unit separately, and it is marked incomplete when any part is
// partial or reported nothing, because then the sum is a lower bound.
type CostSum struct {
	Units []CostUnit `json:"units"`
	// Parts is the number of requests counted, Partial and NotReported how
	// many of them did not carry final counts.
	Parts       int  `json:"parts"`
	Measured    int  `json:"measured"`
	Partial     int  `json:"partial,omitempty"`
	NotReported int  `json:"not_reported,omitempty"`
	Incomplete  bool `json:"incomplete,omitempty"`
	// Requests is the number of root requests of a run sum.
	Requests int `json:"requests,omitempty"`
	// Includes lists what a request's sum counts besides the request itself.
	Includes []CostInclude `json:"includes,omitempty"`
	Summary  string        `json:"summary,omitempty"`
}

func (c *CostSum) clone() *CostSum {
	if c == nil {
		return nil
	}

	clone := *c
	clone.Units = slices.Clone(c.Units)
	for i := range clone.Units {
		clone.Units[i].Tokens = clonePtr(clone.Units[i].Tokens)
		clone.Units[i].USD = clonePtr(clone.Units[i].USD)
		clone.Units[i].Credits = clone.Units[i].Credits.Clone()
		clone.Units[i].PartialTokens = clonePtr(clone.Units[i].PartialTokens)
		clone.Units[i].PartialNanoAIU = clonePtr(clone.Units[i].PartialNanoAIU)
		clone.Units[i].PartialUSD = clonePtr(clone.Units[i].PartialUSD)
	}
	clone.Includes = slices.Clone(c.Includes)
	return &clone
}

// costPart is one request that a sum counts.
type costPart struct {
	requestID string
	kind      string
	record    *CostRecord
}

// costPartsLocked returns the request itself first, then the requests that
// roll up into it: the reviewers and verifier of its review panels, and for a
// correction loop's root each correction round with its own reviews. A
// request that is a part of another is its own record; a restart or a retry
// is a request of its own and rolls up into nothing.
func (s *Service) costPartsLocked(requestID string) []costPart {
	own := s.requests[requestID]
	if own == nil {
		return nil
	}

	parts := []costPart{s.costPartOf(own, "")}
	seen := map[string]bool{requestID: true}
	add := func(id, kind string) *requestRun {
		run := s.requests[id]
		if id == "" || seen[id] || run == nil {
			return nil
		}

		seen[id] = true
		parts = append(parts, s.costPartOf(run, kind))
		return run
	}
	addPanels := func(writer *requestRun) {
		request := writer.request
		for _, panel := range append(slices.Clone(request.ReviewHistory), derefReview(request.Review)...) {
			if panel.WriterRequestID != request.RequestID {
				continue
			}

			for _, member := range panel.Reviewers {
				add(member.RequestID, costKindReview)
			}
			add(panel.ReviewerRequestID, costKindReview)
			if panel.Verification != nil {
				add(panel.Verification.RequestID, costKindVerifier)
			}
		}
	}

	addPanels(own)
	if loop := own.request.Correction; loop != nil {
		for i, round := range loop.Rounds {
			if i > 0 {
				if writer := add(round.WriterRequestID, costKindCorrection); writer != nil {
					addPanels(writer)
				}
			}
			add(round.ReviewerRequestID, costKindReview)
		}
	}

	return parts
}

func (*Service) costPartOf(run *requestRun, kind string) costPart {
	return costPart{requestID: run.request.RequestID, kind: kind, record: run.request.costForSum()}
}

// A final model counter is not necessarily the final request counter.
// A running turn may still spend more, and recovery cannot establish how
// much was spent after the last checkpoint of an interrupted request.
func (r Request) costForSum() *CostRecord {
	if r.Cost == nil || r.Status != working && r.Status != queued && r.Status != interrupted {
		return r.Cost
	}
	c := r.Cost.clone()
	c.final = false
	c.State = CostPartial
	if c.Credits != nil && c.Credits.State == worker.CreditsExact {
		c.Credits.State = worker.CreditsPartial
	}
	return c
}

// costTotalLocked is the sum of a request with the requests that roll up into
// it, or nil when nothing rolls up into it.
func (s *Service) costTotalLocked(requestID string) *CostSum {
	parts := s.costPartsLocked(requestID)
	if len(parts) < 2 {
		return nil
	}

	sum := sumCosts(parts)
	for _, part := range parts[1:] {
		sum.Includes = append(sum.Includes, CostInclude{RequestID: part.requestID, Kind: part.kind})
	}
	sum.Summary = sum.summary()
	return &sum
}

func sumCosts(parts []costPart) CostSum {
	sum := CostSum{Parts: len(parts)}
	units := make(map[[2]string]*CostUnit)
	unit := func(kind string, runtime Runtime) *CostUnit {
		key := [2]string{kind, string(runtime)}
		if units[key] == nil {
			units[key] = &CostUnit{Kind: kind, Runtime: runtime}
		}
		return units[key]
	}

	for _, part := range parts {
		record := costView(part.record)
		// Older Copilot records can contain final tokens without a credit
		// checkpoint. Keep the token measurement, but never let a sum treat
		// the missing price as an exact zero.
		if record.Runtime == RuntimeCopilot && record.reported() && record.Credits == nil {
			record.Credits = &worker.Credits{State: worker.CreditsUnavailable}
		}

		switch {
		case record.Credits == nil && record.State == CostNotReported:
			sum.NotReported++
			continue
		case record.State == CostPartial || record.Credits != nil && (record.Tokens == nil || record.Credits.State != worker.CreditsExact):
			sum.Partial++
		}

		if record.Credits != nil {
			u := unit(costCredits, record.Runtime)
			u.Credits, u.Parts = sumCredits(u.Credits, record.Credits), u.Parts+1
			if record.Credits.State != worker.CreditsExact && record.Credits.NanoAIU != nil {
				partial := *record.Credits.NanoAIU
				if u.PartialNanoAIU != nil {
					partial = addNanoAIU(partial, *u.PartialNanoAIU)
				}
				u.PartialNanoAIU = &partial
			}
		}
		if record.Tokens != nil {
			u := unit(costTokens, record.Runtime)
			u.Tokens, u.Parts = addCostTokens(u.Tokens, *record.Tokens), u.Parts+1
			if record.State == CostPartial {
				u.PartialTokens = addCostTokens(u.PartialTokens, *record.Tokens)
			}
		}
		if record.APIPriceEquivalentUSD != nil {
			u := unit(costAPIPriceUSD, record.Runtime)
			u.USD, u.Parts = addFloat(u.USD, record.APIPriceEquivalentUSD), u.Parts+1
			if record.State == CostPartial {
				u.PartialUSD = addFloat(u.PartialUSD, record.APIPriceEquivalentUSD)
			}
		}
		if record.RuntimeCostUSD != nil {
			u := unit(costRuntimeFigure, record.Runtime)
			u.USD, u.Parts = addFloat(u.USD, record.RuntimeCostUSD), u.Parts+1
			if record.State == CostPartial {
				u.PartialUSD = addFloat(u.PartialUSD, record.RuntimeCostUSD)
			}
		}
	}

	for _, u := range units {
		sum.Units = append(sum.Units, *u)
	}
	slices.SortFunc(sum.Units, func(a, b CostUnit) int {
		if byRuntime := strings.Compare(string(a.Runtime), string(b.Runtime)); byRuntime != 0 {
			return byRuntime
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	if sum.Units == nil {
		sum.Units = []CostUnit{}
	}

	sum.Measured = sum.Parts - sum.Partial - sum.NotReported
	sum.Incomplete = sum.Partial+sum.NotReported > 0
	return sum
}

func addCostTokens(total *TokenCounts, counts TokenCounts) *TokenCounts {
	if total != nil {
		counts = total.plus(counts)
	}
	return &counts
}

// costLine is the one-line cost of a request for a compact view: the sum with
// what rolls up into it, else its own record, else "not reported".
func costLine(record *CostRecord, total *CostSum) string {
	if total != nil && total.Summary != "" {
		return total.Summary
	}
	if record != nil && record.Summary != "" {
		return record.Summary
	}

	return "not reported"
}

// RunCostLine is the sum of a run's requests as ps and the TUI show it. A
// snapshot of a service that predates request costs has no run sums: the line
// then says "not reported", like a run whose requests reported nothing.
func (s Snapshot) RunCostLine(runLabel string) string {
	if sum, ok := s.RunCosts[runLabel]; ok && sum.Summary != "" {
		return sum.Summary
	}

	return "not reported"
}

func (c CostSum) summary() string {
	var units []string
	for _, unit := range c.Units {
		units = append(units, unit.summary())
	}
	text := strings.Join(units, "; ")
	if text == "" {
		text = "not reported"
	}

	if c.Incomplete {
		var missing []string
		if c.Partial > 0 {
			missing = append(missing, groupDigits(int64(c.Partial))+" partial")
		}
		if c.NotReported > 0 {
			missing = append(missing, groupDigits(int64(c.NotReported))+" not reported")
		}
		text += " (incomplete: " + strings.Join(missing, ", ") + " of " + groupDigits(int64(c.Parts)) + ")"
	}
	return text
}

func (u CostUnit) summary() string {
	switch u.Kind {
	case costTokens:
		return string(u.Runtime) + " " + tokenSummary(*u.Tokens) + " tokens"
	case costCredits:
		return string(u.Runtime) + " " + u.Credits.Summary()
	case costAPIPriceUSD:
		return string(u.Runtime) + " " + dollars(*u.USD) + " API-price equivalent"
	default:
		return string(u.Runtime) + " " + dollars(*u.USD) + " estimated by OpenCode"
	}
}

func sumCredits(total, part *worker.Credits) *worker.Credits {
	if total == nil {
		return part.Clone()
	}
	sum := total.Clone()
	if sum.State != part.State {
		sum.State = worker.CreditsPartial
	}
	if part.NanoAIU != nil {
		amount := *part.NanoAIU
		if sum.NanoAIU != nil {
			amount = addNanoAIU(amount, *sum.NanoAIU)
		}
		sum.NanoAIU = &amount
		sum.Measured = sum.Measured || part.Measured
	}
	if sum.State != worker.CreditsExact && sum.NanoAIU != nil && *sum.NanoAIU == 0 {
		sum.NanoAIU, sum.Measured = nil, false
	}
	return sum
}
