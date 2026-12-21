package worker

import (
	"fmt"
	"strings"
)

const NanoAIUPerCredit int64 = 1_000_000_000

type CreditState string

const (
	CreditsExact       CreditState = "exact"
	CreditsPartial     CreditState = "partial"
	CreditsUnavailable CreditState = "unavailable"
)

// Credits holds a Copilot AI credit measurement. A missing amount leaves
// the cost unknown even if the runtime reported a cumulative count.
type Credits struct {
	NanoAIU  *int64      `json:"nano_aiu,omitempty"`
	State    CreditState `json:"state"`
	Measured bool        `json:"measured,omitempty"`
}

func (c *Credits) Clone() *Credits {
	if c == nil {
		return nil
	}
	clone := *c
	if c.NanoAIU != nil {
		amount := *c.NanoAIU
		clone.NanoAIU = &amount
	}
	return &clone
}

// Plus adds the credits of an earlier turn of the same request. The sum has
// no amount when one of the two has none, and is exact only when both are.
func (c *Credits) Plus(earlier *Credits) *Credits {
	if c == nil {
		return nil
	}
	sum := c.Clone()
	if earlier == nil {
		return sum
	}
	if sum.NanoAIU == nil || earlier.NanoAIU == nil {
		sum.NanoAIU, sum.Measured = nil, false
	} else {
		*sum.NanoAIU += *earlier.NanoAIU
		sum.Measured = sum.Measured && earlier.Measured
	}
	if sum.State == CreditsExact {
		sum.State = earlier.State
	}
	return sum
}

// SessionCredits is the last checkpoint and the cap state of a Copilot
// session. Gap means a later prompt may have spent credits that it did not
// report, so the next checkpoint cannot give that request's own delta.
type SessionCredits struct {
	LastNanoAIU *int64      `json:"last_nano_aiu,omitempty"`
	State       CreditState `json:"state,omitempty"`
	Gap         bool        `json:"gap,omitempty"`
	Exhausted   string      `json:"exhausted,omitempty"`
}

// FreshSessionCredits is the known balance of a newly created session.
func FreshSessionCredits() SessionCredits {
	zero := int64(0)
	return SessionCredits{LastNanoAIU: &zero, State: CreditsExact}
}

func (c Credits) Summary() string {
	if c.State == CreditsUnavailable || c.NanoAIU == nil {
		return "credits (" + string(c.State) + ")"
	}
	state := string(c.State)
	if c.State == CreditsExact && c.Measured {
		state = "measured"
	}
	return FormatCredits(*c.NanoAIU) + " credits (" + state + ")"
}

// FormatCredits displays up to three decimal places and keeps a nonzero
// amount distinguishable from zero.
func FormatCredits(nanoAIU int64) string {
	const nanoPerMilli = NanoAIUPerCredit / 1000
	if nanoAIU > 0 && nanoAIU < nanoPerMilli {
		return "<0.001"
	}
	whole, remainder := nanoAIU/NanoAIUPerCredit, nanoAIU%NanoAIUPerCredit
	milli := (remainder + nanoPerMilli/2) / nanoPerMilli
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%03d", whole+milli/1000, milli%1000), "0"), ".")
}
