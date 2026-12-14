package core

import (
	"fmt"
	"log"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// CostState says how much of a request's usage its runtime reported.
type CostState string

const (
	// CostMeasured: the runtime reported the request's totals, which are the
	// provider's own counts.
	CostMeasured CostState = "measured"
	// CostPartial: some counts arrived, but the request ended, or still runs,
	// without the runtime's final totals. The counts are a lower bound.
	CostPartial CostState = "partial"
	// CostNotReported: the runtime reported nothing for the request. It is
	// never shown as 0 tokens.
	CostNotReported CostState = "not_reported"
)

// CostRecord is what one request cost, as its runtime reported it: tokens
// (input, output, cached), and where the runtime gives one, a dollar figure
// that is labeled for what it is. It is stored with the request. A record of a
// build that did not keep one is missing, which every output shows as
// not reported.
type CostRecord struct {
	State   CostState `json:"state"`
	Runtime Runtime   `json:"runtime,omitempty"`
	// Tokens are the counts the runtime reported for this request alone,
	// never the worker's session total (usage). Input includes the cached
	// input; output includes the reasoning tokens where the runtime counts
	// them separately.
	Tokens  *TokenCounts    `json:"tokens,omitempty"`
	Credits *worker.Credits `json:"credits,omitempty"`
	// APIPriceEquivalentUSD is the dollar amount Claude Code reports
	// (total_cost_usd): its tokens at API list prices. It is not a bill:
	// with a subscription nothing is charged per request. Billing says how
	// the worker is billed.
	APIPriceEquivalentUSD *float64 `json:"api_price_equivalent_usd,omitempty"`
	Billing               string   `json:"billing,omitempty"`
	// RuntimeCostUSD is the cost figure OpenCode reports with its usage
	// updates, in its own computation. It is OpenCode's figure, not measured.
	RuntimeCostUSD *float64 `json:"runtime_cost_usd,omitempty"`
	// Summary is one line for people, set on the copies the service returns
	// and never stored.
	Summary string `json:"summary,omitempty"`

	// final is set once the runtime closed the request with its totals; it
	// survives an update that arrives later, with or without tokens.
	final bool
}

func (c *CostRecord) clone() *CostRecord {
	if c == nil {
		return nil
	}

	clone := *c
	clone.Tokens = clonePtr(c.Tokens)
	clone.Credits = c.Credits.Clone()
	clone.APIPriceEquivalentUSD = clonePtr(c.APIPriceEquivalentUSD)
	clone.RuntimeCostUSD = clonePtr(c.RuntimeCostUSD)
	return &clone
}

func addFloat(total *float64, increase *float64) *float64 {
	if increase == nil {
		return total
	}

	sum := *increase
	if total != nil {
		sum += *total
	}
	return &sum
}

// add counts a report of the runtime into the record.
func (c *CostRecord) add(runtime Runtime, usage worker.RequestUsage) {
	c.Runtime = runtime
	if usage.HasTokens {
		sum := TokenCounts{}
		if c.Tokens != nil {
			sum = *c.Tokens
		}
		added := sum.plus(TokenCounts(usage.Tokens))
		c.Tokens = &added
	}
	c.APIPriceEquivalentUSD = addFloat(c.APIPriceEquivalentUSD, usage.APIPriceUSD)
	c.RuntimeCostUSD = addFloat(c.RuntimeCostUSD, usage.RuntimeCostUSD)
	if usage.Credits != nil {
		c.Credits = usage.Credits.Clone()
	}
	if usage.Billing != "" {
		c.Billing = usage.Billing
	}

	c.final = c.final || usage.Final
	c.refreshState()
}

func (c *CostRecord) reported() bool {
	return c.Tokens != nil || c.APIPriceEquivalentUSD != nil || c.RuntimeCostUSD != nil
}

func (c *CostRecord) refreshState() {
	// A record read from the state directory knows only its state.
	c.final = c.final || c.State == CostMeasured
	switch {
	case !c.reported():
		c.State = CostNotReported
	case c.final:
		c.State = CostMeasured
	default:
		c.State = CostPartial
	}
}

// costView is the record a request returns: a request without a record shows
// as not reported, and every record carries its summary line.
func costView(record *CostRecord) *CostRecord {
	view := record.clone()
	if view == nil {
		view = &CostRecord{}
	}
	view.refreshState()
	view.Summary = view.summary()
	return view
}

func (c CostRecord) summary() string {
	if !c.reported() && c.Credits == nil {
		return "not reported"
	}

	// The state describes the tokens only: a dollar figure is never measured,
	// so it is its own part with its own label.
	parts := []string{}
	if c.Tokens != nil {
		parts = append(parts, "tokens ("+string(c.State)+"): "+tokenSummary(*c.Tokens))
	}
	if c.Credits != nil {
		parts = append(parts, c.Credits.Summary())
	}
	if c.APIPriceEquivalentUSD != nil {
		text := dollars(*c.APIPriceEquivalentUSD) + " API-price equivalent"
		if billing := billingLabel(c.Billing); billing != "" {
			text += " (" + billing + ")"
		}
		parts = append(parts, text)
	}
	if c.RuntimeCostUSD != nil {
		parts = append(parts, dollars(*c.RuntimeCostUSD)+" as the runtime reports it, not measured")
	}

	return strings.Join(parts, " · ")
}

func billingLabel(billing string) string {
	switch billing {
	case worker.BillingSubscription:
		return "subscription"
	case worker.BillingAPIKey:
		return "API key"
	case worker.BillingOther:
		return "no API key, no subscription login"
	default:
		return ""
	}
}

func tokenSummary(tokens TokenCounts) string {
	text := groupDigits(tokens.InputTokens) + " in"
	if tokens.CachedInputTokens > 0 {
		text += " (" + groupDigits(tokens.CachedInputTokens) + " cached)"
	}
	return text + ", " + groupDigits(tokens.OutputTokens) + " out"
}

func dollars(amount float64) string {
	return fmt.Sprintf("$%.4f", amount)
}

func groupDigits(n int64) string {
	text := fmt.Sprintf("%d", n)
	sign := ""
	if strings.HasPrefix(text, "-") {
		sign, text = "-", text[1:]
	}
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return sign + text
}

// recordRequestUsage adds what a runtime reported about the request to its
// cost record. A runtime may report after the request ended (Codex sends token
// counts late), so a finished request's record is written again. It is the
// request's own record: the worker's session total (usage) is separate.
func (s *Service) recordRequestUsage(run *workerRun, request *requestRun, usage worker.RequestUsage) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if request.request.Cost == nil {
		request.request.Cost = &CostRecord{}
	}
	request.request.Cost.add(run.worker.Runtime.orDefault(), usage)

	if run.active == request {
		s.scheduleProgressSave(run, request)
		return
	}
	if request.request.finished() {
		if err := s.checkpoint(&request.request); err != nil {
			log.Printf("record cost of %s: %v", request.request.RequestID, err)
		}
	}
}

func (c TokenCounts) plus(other TokenCounts) TokenCounts {
	return TokenCounts(worker.TokenCounts(c).Add(worker.TokenCounts(other)))
}
